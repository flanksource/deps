package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/deps/start"
)

var _ = Describe("prefixWriter", func() {
	It("prefixes each complete line and holds back a partial one", func() {
		var out bytes.Buffer
		writer := newPrefixWriter(&out, "postgres", false)

		_, err := writer.Write([]byte("LOG:  starting\nLOG:  listen"))
		Expect(err).ToNot(HaveOccurred())
		Expect(out.String()).To(Equal("postgres │ LOG:  starting\n"))

		_, err = writer.Write([]byte("ing on 5432\n"))
		Expect(err).ToNot(HaveOccurred())
		Expect(out.String()).To(Equal("postgres │ LOG:  starting\npostgres │ LOG:  listening on 5432\n"))
	})

	It("flushes a trailing line that never got a newline", func() {
		var out bytes.Buffer
		writer := newPrefixWriter(&out, "valkey", false)

		_, err := writer.Write([]byte("Ready to accept connections"))
		Expect(err).ToNot(HaveOccurred())
		Expect(out.String()).To(BeEmpty())

		writer.Flush()
		Expect(out.String()).To(Equal("valkey │ Ready to accept connections\n"))
	})

	It("strips carriage returns so CRLF output stays on one line", func() {
		var out bytes.Buffer
		writer := newPrefixWriter(&out, "nats", false)

		_, err := writer.Write([]byte("listening\r\n"))
		Expect(err).ToNot(HaveOccurred())
		Expect(out.String()).To(Equal("nats │ listening\n"))
	})

	It("colours the prefix only when writing to a terminal", func() {
		var plain, ansi bytes.Buffer
		_, err := newPrefixWriter(&plain, "postgres", false).Write([]byte("x\n"))
		Expect(err).ToNot(HaveOccurred())
		_, err = newPrefixWriter(&ansi, "postgres", true).Write([]byte("x\n"))
		Expect(err).ToNot(HaveOccurred())

		Expect(plain.String()).ToNot(ContainSubstring("\x1b["))
		Expect(ansi.String()).To(ContainSubstring("\x1b["))
	})
})

var _ = Describe("portsLabel", func() {
	It("renders ports as URLs terminals can linkify", func() {
		Expect(portsLabel([]int{5432, 9200})).To(Equal("http://localhost:5432 http://localhost:9200"))
	})

	It("is empty when no ports are known", func() {
		Expect(portsLabel(nil)).To(BeEmpty())
	})
})

var _ = DescribeTable("printReady",
	func(endpoint string, ports map[string]int, expected string) {
		path := filepath.Join(GinkgoT().TempDir(), "stderr")
		stderr, err := os.Create(path)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(stderr.Close)
		originalStderr := os.Stderr
		os.Stderr = stderr
		defer func() { os.Stderr = originalStderr }()

		info := start.ServiceInfo{Ports: ports}
		info.Connection.URL = endpoint
		printReady("web", info, time.Second)

		output, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(output)).To(HaveSuffix(expected + " (1s)\n"))
	},
	Entry("prints a single HTTP origin without the query", "http://localhost:8080/?token=example",
		map[string]int{"http": 8080}, "web ready on http://localhost:8080"),
	Entry("preserves HTTPS and the IPv6 port while dropping URL details", "https://user:example@[::1]:8443/admin?token=example#session",
		map[string]int{"https": 8443}, "web ready on https://[::1]:8443"),
	Entry("drops a bare query delimiter", "http://localhost:8080?",
		map[string]int{"http": 8080}, "web ready on http://localhost:8080"),
	Entry("uses the published port for an HTTP URL without a host", "http:opaque?token=example",
		map[string]int{"http": 8080}, "web ready on http://localhost:8080"),
	Entry("uses the published port for a non-HTTP URL", "redis://localhost:6379/0",
		map[string]int{"redis": 6379}, "web ready on http://localhost:6379"),
	Entry("lists all published ports for a multi-port service", "https://localhost:8443/?token=example",
		map[string]int{"https": 8443, "admin": 9000}, "web ready on http://localhost:8443 http://localhost:9000"),
	Entry("omits the address when no ports are published", "https://localhost:8443/?token=example",
		nil, "web ready"),
)

var _ = Describe("log tailing", func() {
	It("shows only output appended after the tail was recorded", func() {
		path := filepath.Join(GinkgoT().TempDir(), "service.log")
		Expect(os.WriteFile(path, []byte("from an earlier run\n"), 0o644)).To(Succeed())

		tail := logTailFrom(path)
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(file.Close)
		_, err = file.WriteString("from this run\n")
		Expect(err).ToNot(HaveOccurred())

		var out bytes.Buffer
		writer := newPrefixWriter(&out, "postgres", false)
		ctx, cancel := context.WithCancel(context.Background())
		tailLogsUntil(ctx, writer, tail)
		Eventually(out.String).Should(Equal("postgres │ from this run\n"))
		cancel()
	})

	It("waits for a log file the supervisor has not created yet", func() {
		path := filepath.Join(GinkgoT().TempDir(), "service.log")
		tail := logTailFrom(path)

		var out bytes.Buffer
		writer := newPrefixWriter(&out, "postgres", false)
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		tailLogsUntil(ctx, writer, tail)

		time.Sleep(50 * time.Millisecond)
		Expect(os.WriteFile(path, []byte("started\n"), 0o644)).To(Succeed())
		Eventually(out.String, time.Second).Should(Equal("postgres │ started\n"))
	})
})
