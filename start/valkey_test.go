package start

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/flanksource/deps/pkg/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Valkey", func() {
	DescribeTable("picks the native build only where one is published", func(os, arch string, want RuntimeKind) {
		_, spec, ok := config.GetService("valkey")
		Expect(ok).To(BeTrue())
		Expect(selectRuntime(*spec, "", os, arch)).To(Equal(want))
	},
		Entry("Linux amd64", "linux", "amd64", RuntimeBinary),
		Entry("Linux arm64", "linux", "arm64", RuntimeBinary),
		Entry("macOS", "darwin", "arm64", RuntimeDocker),
	)

	DescribeTable("renders the native server's listener", func(parameters map[string]string, want []string) {
		_, spec, ok := config.GetService("valkey")
		Expect(ok).To(BeTrue())
		values, _, err := resolveServiceParameters(*spec, RuntimeBinary, parameters)
		Expect(err).NotTo(HaveOccurred())
		svc := testContext(*spec, Options{Port: 16379})
		svc.Parameters = values
		args, err := renderArguments("binary.args", spec.Binary.Args, templateData(svc, "localhost:16379", ""))
		Expect(err).NotTo(HaveOccurred())
		Expect(args[len(args)-len(want):]).To(Equal(want))
	},
		Entry("plain", nil, []string{"--port", "16379"}),
		Entry("TLS", map[string]string{"tls": "true", "tls-dir": "/certs"}, []string{
			"--port", "0", "--tls-port", "16379", "--tls-cert-file", "/certs/server.crt", "--tls-key-file", "/certs/server.key",
			"--tls-ca-cert-file", "/certs/ca.crt", "--tls-auth-clients", "no",
		}),
	)
})

var _ = Describe("native TLS configuration", func() {
	It("changes only when a served certificate changes", func() {
		_, spec, ok := config.GetService("valkey")
		Expect(ok).To(BeTrue())
		dir := GinkgoT().TempDir()
		for _, name := range tlsServerFiles {
			Expect(os.WriteFile(filepath.Join(dir, name), []byte("first "+name), 0o600)).To(Succeed())
		}
		svc := testContext(*spec, Options{Parameters: map[string]string{"tls": "true", "tls-dir": dir}})
		before, err := baseEffectiveConfig(svc, RuntimeBinary)
		Expect(err).NotTo(HaveOccurred())
		same, err := baseEffectiveConfig(svc, RuntimeBinary)
		Expect(err).NotTo(HaveOccurred())
		Expect(NewConfigChange(before, same)).To(BeNil())

		for _, name := range tlsServerFiles {
			Expect(os.WriteFile(filepath.Join(dir, name), []byte("second "+name), 0o600)).To(Succeed())
			after, err := baseEffectiveConfig(svc, RuntimeBinary)
			Expect(err).NotTo(HaveOccurred())
			Expect(NewConfigChange(before, after)).NotTo(BeNil(), name)
			before = after
		}
	})
	It("records no files without TLS", func() {
		_, spec, _ := config.GetService("valkey")
		effective, err := baseEffectiveConfig(testContext(*spec, Options{Parameters: map[string]string{"tls": "false"}}), RuntimeBinary)
		Expect(err).NotTo(HaveOccurred())
		Expect(effective.Files).To(BeEmpty())
	})
})

var _ = Describe("Valkey native runtime", Label("integration"), func() {
	It("installs, serves authenticated commands and stops", func(ctx SpecContext) {
		if runtime.GOOS != "linux" {
			Skip("valkey publishes Linux builds only")
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		port := listener.Addr().(*net.TCPAddr).Port
		Expect(listener.Close()).To(Succeed())
		opts := []Option{WithStateDir(GinkgoT().TempDir()), WithPort(port)}
		instance, err := Start(ctx, "valkey", opts...)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = Stop(context.Background(), "valkey", opts...) })
		Expect(instance.Runtime).To(Equal(RuntimeBinary))

		binary, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(instance.State.PID), "exe"))
		Expect(err).NotTo(HaveOccurred())
		cli := func(args ...string) string {
			output, err := exec.CommandContext(ctx, filepath.Join(filepath.Dir(binary), "valkey-cli"), append([]string{"--no-auth-warning", "-u", instance.Connection.URL}, args...)...).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(output))
			return strings.TrimSpace(string(output))
		}
		Expect(cli("set", "greeting", "hello")).To(Equal("OK"))
		Expect(cli("get", "greeting")).To(Equal("hello"))
		Expect(Stop(ctx, "valkey", opts...)).To(Succeed())
		_, err = net.Dial("tcp", listener.Addr().String())
		Expect(err).To(HaveOccurred())
	})
})
