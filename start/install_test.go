package start

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/deps/pkg/config"
	"github.com/flanksource/deps/pkg/manager"
	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// stubManager resolves every version to one download, and counts how often it is asked.
type stubManager struct {
	manager.PackageManager
	url      string
	resolved int
}

func (*stubManager) Name() string { return "stub-service-packages" }

func (m *stubManager) DiscoverVersions(context.Context, types.Package, platform.Platform, int) ([]types.Version, error) {
	return []types.Version{{Version: "1.2.3", Tag: "v1.2.3"}}, nil
}

func (m *stubManager) Resolve(_ context.Context, pkg types.Package, version string, plat platform.Platform) (*types.Resolution, error) {
	m.resolved++
	return &types.Resolution{Package: pkg, Version: version, Platform: plat, DownloadURL: m.url + "/" + pkg.Name}, nil
}

var _ = Describe("installing the programs of a service", func() {
	const existing = "#!/bin/sh\necho 0.9.0\n"
	var (
		downloaded      string
		server          *httptest.Server
		packages        *stubManager
		binDir, pathDir string
		svc             *ServiceContext
	)

	write := func(dir, name string) {
		Expect(os.WriteFile(filepath.Join(dir, name), []byte(existing), 0o755)).To(Succeed())
	}
	contentOf := func(name string) string {
		content, err := os.ReadFile(filepath.Join(binDir, name))
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		binDir, pathDir = filepath.Join(home, ".deps", "bin"), GinkgoT().TempDir()
		Expect(os.MkdirAll(binDir, 0o755)).To(Succeed())
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("PATH", pathDir+":/usr/bin:/bin")

		downloaded = "#!/bin/sh\necho 1.2.3\n"
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(downloaded)) }))
		DeferCleanup(server.Close)
		packages = &stubManager{url: server.URL}
		manager.GetGlobalRegistry().Register(packages)

		previous := config.GetGlobalRegistry()
		DeferCleanup(func() { config.SetGlobalRegistry(previous) })
		registry := map[string]types.Package{}
		for name, binary := range map[string]string{"stub-server": "", "stub-store": "", "stub-alias": "stub-alias-bin"} {
			registry[name] = types.Package{Name: name, BinaryName: binary, Manager: packages.Name(), VersionCommand: "--version", VersionRegex: `(\d+\.\d+\.\d+)`}
		}
		config.SetGlobalRegistry(&types.DepsConfig{Registry: registry})
		svc = &ServiceContext{Name: "stub-server"}
	})

	It("installs a program that is only elsewhere on PATH, since services run it from the bin dir", func() {
		write(pathDir, "stub-server")
		write(pathDir, "stub-store")

		Expect(installServicePackages(context.Background(), svc, "", "stub-store")).To(Succeed())

		Expect(svc.BinDir).To(Equal(binDir))
		Expect(contentOf("stub-server")).To(Equal(downloaded))
		Expect(contentOf("stub-store")).To(Equal(downloaded))
	})

	It("uses what is in the bin dir as it is, without looking for a version", func() {
		write(binDir, "stub-server")
		write(binDir, "stub-store")
		write(binDir, "stub-alias-bin")
		for _, name := range []string{"stub-server", "stub-store", "stub-alias-bin"} {
			write(pathDir, name)
		}

		Expect(installServicePackages(context.Background(), svc, "", "stub-store", "stub-alias")).To(Succeed())

		Expect(contentOf("stub-server")).To(Equal(existing))
		Expect(contentOf("stub-store")).To(Equal(existing))
		Expect(packages.resolved).To(BeZero())
	})

	It("does not start a download that was rejected, however often it is tried", func() {
		write(pathDir, "stub-server")
		downloaded = "#!/bin/sh\necho 0.1.0\n"

		for range 2 {
			Expect(installServicePackages(context.Background(), svc, "")).To(MatchError(ContainSubstring("0.1.0")))
		}
	})

	It("says why it needs a download when the program is on PATH", func() {
		write(pathDir, "stub-server")
		server.Close()

		Expect(installServicePackages(context.Background(), svc, "")).To(MatchError(ContainSubstring(
			"services run stub-server from " + binDir + ", not from PATH, and it could not be installed there")))
	})
})

var _ = Describe("kube-apiserver live", Label("integration"), func() {
	freePorts := func() Option { return WithPorts(map[string]int{"api": freePort(), "etcd": freePort()}) }

	It("answers as soon as it is ready", func() {
		ctx := context.Background()
		opts := []Option{WithStateDir(GinkgoT().TempDir()), WithRuntime(RuntimeBinary), freePorts(), WithWaitTimeout(3 * time.Minute)}
		instance, err := Start(ctx, "kube-apiserver", opts...)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(Stop(ctx, "kube-apiserver", opts...)).To(Succeed()) })

		request, err := http.NewRequest(http.MethodGet, instance.Connection.URL+"/api/v1/namespaces", nil)
		Expect(err).NotTo(HaveOccurred())
		request.Header.Set("Authorization", "Bearer "+instance.Connection.Password)
		client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
		response, err := client.Do(request)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = response.Body.Close() }()
		Expect(response.StatusCode).To(Equal(http.StatusOK))
	})

	It("is not ready without etcd, though its port is open", func() {
		home := GinkgoT().TempDir()
		binDir := filepath.Join(home, ".deps", "bin")
		Expect(os.MkdirAll(binDir, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(binDir, "etcd"), []byte("#!/bin/sh\nexit 1\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("HOME", home)

		opts := []Option{WithStateDir(GinkgoT().TempDir()), WithRuntime(RuntimeBinary), freePorts()}
		DeferCleanup(func() { _ = Stop(context.Background(), "kube-apiserver", opts...) })
		_, err := Start(context.Background(), "kube-apiserver", opts...)
		Expect(err).To(MatchError(ContainSubstring("process exited before becoming ready")))
	})
})
