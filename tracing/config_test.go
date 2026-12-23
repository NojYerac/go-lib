package tracing_test

import (
	"os"

	"github.com/nojyerac/go-lib/config"
	"github.com/nojyerac/go-lib/log"
	"github.com/nojyerac/go-lib/tracing"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"
)

var _ = Describe("Configuration loading", func() {
	const (
		prefix   = "tracingcfg"
		envType  = "TRACINGCFG_EXPORTER_TYPE"
		envFile  = "TRACINGCFG_FILE_PATH"
		envOtlp  = "TRACINGCFG_OTLP_ENDPOINT"
		endpoint = "localhost:4317"

		missingEndpoint = "'otlp_endpoint' failed on the 'required_if' tag"
		badEndpoint     = "'otlp_endpoint' failed on the 'hostname_port' tag"
	)

	BeforeEach(func() {
		// NewConfigLoader registers flags on the global flag set and WithArgs
		// replaces os.Args, so give each spec its own and restore them after.
		args, flags := os.Args, pflag.CommandLine
		pflag.CommandLine = pflag.NewFlagSet(args[0], pflag.ContinueOnError)
		DeferCleanup(func() {
			os.Args, pflag.CommandLine = args, flags
		})
	})

	load := func(exporterType, otlpEndpoint string) (*tracing.Configuration, error) {
		t := GinkgoT()
		t.Setenv(envType, exporterType)
		t.Setenv(envFile, "trace.json")
		t.Setenv(envOtlp, otlpEndpoint)
		loader := config.NewConfigLoader(prefix, config.WithLogger(log.Nop()), config.WithArgs("-c", t.TempDir()))
		conf := &tracing.Configuration{}
		Expect(loader.RegisterConfig(conf)).To(Succeed())
		return conf, loader.InitAndValidate()
	}

	DescribeTable("accepts a set endpoint",
		func(exporterType string) {
			conf, err := load(exporterType, endpoint)
			Expect(err).NotTo(HaveOccurred())
			Expect(conf.ExporterType).To(Equal(exporterType))
			Expect(conf.OtlpEndpoint).To(Equal(endpoint))
		},
		Entry("stdout", "stdout"),
		Entry("file", exporterFile),
		Entry("otlp_http", "otlp_http"),
		Entry("otlp_grpc", "otlp_grpc"),
		Entry("noop", "noop"),
	)

	DescribeTable("accepts an unset endpoint for exporters that do not use it",
		func(exporterType string) {
			conf, err := load(exporterType, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(conf.OtlpEndpoint).To(BeEmpty())
		},
		Entry("stdout", "stdout"),
		Entry("file", exporterFile),
		Entry("noop", "noop"),
	)

	DescribeTable("requires an endpoint for the OTLP exporters",
		func(exporterType string) {
			_, err := load(exporterType, "")
			Expect(err).To(MatchError(ContainSubstring(missingEndpoint)))
		},
		Entry("otlp_http", "otlp_http"),
		Entry("otlp_grpc", "otlp_grpc"),
	)

	DescribeTable("rejects an endpoint that is not host:port",
		func(exporterType string) {
			_, err := load(exporterType, "not-a-host-port")
			Expect(err).To(MatchError(ContainSubstring(badEndpoint)))
		},
		Entry("stdout", "stdout"),
		Entry("file", exporterFile),
		Entry("otlp_http", "otlp_http"),
		Entry("otlp_grpc", "otlp_grpc"),
		Entry("noop", "noop"),
	)
})
