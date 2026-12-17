package config

import (
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/deps/pkg/types"
	"github.com/flanksource/deps/pkg/version"
)

var identifierSafe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]*$`)

var _ = Describe("Service registry", func() {
	It("provides all three Silo runtimes", func() {
		pkg, spec, ok := GetService("silo")
		Expect(ok).To(BeTrue())
		Expect(pkg.Repo).To(Equal("pgsty/silo"))
		Expect(spec.Runtimes()).To(Equal([]string{"binary", "docker", "helm"}))
		Expect(spec.Type).To(Equal("aws"))
	})
	var config *types.DepsConfig

	BeforeEach(func() {
		var err error
		config, err = LoadDefaultConfig()
		Expect(err).ToNot(HaveOccurred())
	})

	It("attaches service specs to existing registry entries", func() {
		pg, ok := config.Registry["postgres"]
		Expect(ok).To(BeTrue())
		Expect(pg.Service).ToNot(BeNil())
		Expect(pg.Service.Type).To(Equal("postgres"))
		Expect(pg.Service.Binary).ToNot(BeNil(), "postgres has an installable artifact")
		Expect(pg.Manager).To(Equal("maven"), "service spec must not clobber install metadata")
	})

	It("creates service-only entries for services without artifacts", func() {
		for _, name := range []string{"mysql", "mssql", "rabbitmq", "ministack"} {
			pkg, ok := config.Registry[name]
			Expect(ok).To(BeTrue(), name)
			Expect(pkg.Service).ToNot(BeNil(), name)
			Expect(pkg.Service.Binary).To(BeNil(), name+" has no binary runtime")
			Expect(pkg.Name).To(Equal(name))
		}
	})

	It("runs Valkey from its Linux builds, keeping TLS available in both local runtimes", func() {
		pkg, spec, ok := GetService("valkey")
		Expect(ok).To(BeTrue())
		Expect(pkg.Repo).To(Equal("valkey-io/valkey"))
		Expect(spec.Runtimes()).To(Equal([]string{"binary", "docker", "helm"}))
		Expect(spec.Binary.Platforms).To(Equal([]string{"linux-*"}))
		for _, name := range []string{"tls", "tls-dir", "tls-auth-clients"} {
			Expect(spec.Parameters[name].Runtimes).To(Equal([]string{"binary", "docker"}), name)
			Expect(config.Registry["redis"].Service.Parameters[name].Runtimes).To(Equal([]string{"docker"}), name)
		}
	})

	DescribeTable("registers cloud storage emulator targets",
		func(name, connectionType string, ports []types.ServicePort, runtimes []string) {
			_, spec, ok := GetService(name)
			Expect(ok).To(BeTrue(), name)
			Expect(spec.Type).To(Equal(connectionType))
			Expect(spec.Ports).To(Equal(ports))
			Expect(spec.Runtimes()).To(Equal(runtimes))
		},
		Entry("GCS", "gcs", "gcs", []types.ServicePort{{Name: "http", Port: 4443}}, []string{"binary", "docker"}),
		Entry("fake-gcs-server", "fake-gcs-server", "gcs", []types.ServicePort{{Name: "http", Port: 4443}}, []string{"binary", "docker"}),
		Entry("Azurite", "azurite", "azure", []types.ServicePort{{Name: "blob", Port: 10000}, {Name: "queue", Port: 10001}, {Name: "table", Port: 10002}}, []string{"docker"}),
		Entry("AWS Emulator", "aws-emulator", "aws", []types.ServicePort{{Name: "https", Port: 9297}}, []string{"docker"}),
	)

	It("passes config validation with service-only entries present", func() {
		Expect(ValidateConfig(config)).To(Succeed())
	})

	It("normalizes four-part ClickHouse releases as valid semantic versions", func() {
		clickhouse := config.Registry["clickhouse"]
		versions, err := version.ApplyVersionExpr([]types.Version{{
			Tag:     "v26.2.4.23-stable",
			Version: version.Normalize("v26.2.4.23-stable"),
		}}, clickhouse.VersionExpr)
		Expect(err).ToNot(HaveOccurred())

		versions = version.FilterToValidSemver(versions)
		Expect(versions).To(HaveLen(1))
		Expect(versions[0].Version).To(Equal("26.2.4+23"))
	})

	It("defines consistent specs for every service", func() {
		services := map[string]*types.ServiceSpec{}
		for name, pkg := range config.Registry {
			if pkg.Service != nil {
				services[name] = pkg.Service
			}
		}
		Expect(len(services)).To(BeNumerically(">=", 22))

		for name, spec := range services {
			Expect(spec.Type).ToNot(BeEmpty(), name)
			Expect(spec.Runtimes()).ToNot(BeEmpty(), name)
			Expect(spec.URL).ToNot(BeEmpty(), name)

			_, hasPrimary := spec.PrimaryPort()
			Expect(hasPrimary).To(BeTrue(), name)

			portNames := map[string]bool{}
			for _, p := range spec.Ports {
				Expect(p.Name).To(MatchRegexp(identifierSafe.String()), "%s port %q must be identifier-safe for templating", name, p.Name)
				Expect(p.Port).To(BeNumerically(">", 0), name)
				portNames[p.Name] = true
			}

			for _, h := range []*types.HealthCheck{spec.Health, healthOf(spec.Binary), healthOf(spec.Docker), healthOf(spec.Helm)} {
				if h != nil && h.Port != "" {
					Expect(portNames).To(HaveKey(h.Port), "%s health references unknown port %q", name, h.Port)
				}
			}

			if spec.Helm != nil {
				Expect(spec.Helm.Chart).ToNot(BeEmpty(), name)
				Expect(spec.Helm.Chart).ToNot(ContainSubstring("bitnami"), name)
				Expect(spec.Helm.ResourcePrefix).ToNot(BeEmpty(), name)
				Expect(spec.Helm.PortSet).ToNot(BeEmpty(), name)
				for _, parameter := range []string{"cpu-request", "cpu-limit", "memory-request", "memory-limit"} {
					Expect(spec.Parameters).To(HaveKey(parameter), "%s must expose --%s", name, parameter)
				}
				if spec.Helm.Secret != nil {
					Expect(spec.Helm.Secret.Name).ToNot(BeEmpty(), name)
					Expect(spec.Helm.Secret.Key).ToNot(BeEmpty(), name)
				}
				if spec.Docker != nil && spec.Docker.DataPath != "" {
					Expect(spec.Helm.Volume).ToNot(BeNil(), "%s must map its primary helm data volume", name)
					Expect(spec.Helm.Volume.Modes).To(HaveKey("persistent"), "%s must support persistent helm storage", name)
				}
			}
			if spec.Docker != nil {
				Expect(spec.Docker.Image).ToNot(BeEmpty(), name)
				Expect(spec.Docker.Image).ToNot(ContainSubstring("bitnami"), name)
			}
		}
	})

	DescribeTable("defines service-specific parameters",
		func(service string, parameters ...string) {
			_, spec, ok := GetService(service)
			Expect(ok).To(BeTrue())
			for _, parameter := range parameters {
				Expect(spec.Parameters).To(HaveKey(parameter))
			}
		},
		Entry("OpenSearch JVM heap", "opensearch", "jvm-memory"),
		Entry("Elasticsearch JVM heap", "elasticsearch", "jvm-memory"),
		Entry("NATS JetStream", "nats", "jetstream"),
		Entry("Rclone region", "rclone", "region"),
		Entry("Ministack region", "ministack", "region"),
	)

	It("resolves services through GetService", func() {
		pkg, spec, ok := GetService("postgres")
		Expect(ok).To(BeTrue())
		Expect(spec.Type).To(Equal("postgres"))
		Expect(pkg.Name).To(Equal("postgres-embedded"))

		_, _, ok = GetService("jq")
		Expect(ok).To(BeFalse(), "jq is not a service")
	})

	It("lets user config override a whole service block", func() {
		defaultPkg := config.Registry["postgres"]
		userPkg := types.Package{Service: &types.ServiceSpec{Type: "postgres", URL: "custom://{{.host}}"}}
		merged := mergePackage(defaultPkg, userPkg)
		Expect(merged.Service.URL).To(Equal("custom://{{.host}}"))
		Expect(merged.Manager).To(Equal("maven"))
	})
})

func healthOf(v any) *types.HealthCheck {
	switch r := v.(type) {
	case *types.BinaryRuntime:
		if r != nil {
			return r.Health
		}
	case *types.DockerRuntime:
		if r != nil {
			return r.Health
		}
	case *types.HelmRuntime:
		if r != nil {
			return r.Health
		}
	}
	return nil
}
