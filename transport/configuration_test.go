package transport_test

import (
	"os"
	"path/filepath"
	"time"

	"github.com/nojyerac/go-lib/config"
	"github.com/nojyerac/go-lib/log"
	. "github.com/nojyerac/go-lib/transport"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"
)

type timeouts struct {
	shutdown, forceStop, readHeader time.Duration
}

func timeoutsOf(c *Configuration) timeouts {
	return timeouts{c.ShutdownTimeout, c.ForceStopTimeout, c.ReadHeaderTimeout}
}

var defaultTimeouts = timeouts{15 * time.Second, time.Second, 10 * time.Second}

var _ = Describe("Configuration timeouts", func() {
	It("has defaults in NewConfiguration", func() {
		Expect(timeoutsOf(NewConfiguration())).To(Equal(defaultTimeouts))
	})

	DescribeTable("are what the server reads",
		func(set, want timeouts) {
			conf := localConfig()
			conf.ShutdownTimeout = set.shutdown
			conf.ForceStopTimeout = set.forceStop
			conf.ReadHeaderTimeout = set.readHeader

			s, err := NewServer(conf)
			Expect(err).NotTo(HaveOccurred())

			got := ServerConfig(s)
			Expect(timeoutsOf(&got)).To(Equal(want))
			Expect(timeoutsOf(conf)).To(Equal(set), "the caller's Configuration is not changed")
		},
		Entry("zero keeps every default", timeouts{}, defaultTimeouts),
		Entry("ShutdownTimeout overrides its default",
			timeouts{shutdown: time.Minute},
			timeouts{time.Minute, time.Second, 10 * time.Second}),
		Entry("ForceStopTimeout overrides its default",
			timeouts{forceStop: time.Minute},
			timeouts{15 * time.Second, time.Minute, 10 * time.Second}),
		Entry("ReadHeaderTimeout overrides its default",
			timeouts{readHeader: time.Minute},
			timeouts{15 * time.Second, time.Second, time.Minute}),
	)

	DescribeTable("cannot be negative in NewServer",
		func(set timeouts, name string) {
			conf := localConfig()
			conf.ShutdownTimeout = set.shutdown
			conf.ForceStopTimeout = set.forceStop
			conf.ReadHeaderTimeout = set.readHeader

			_, err := NewServer(conf)
			Expect(err).To(MatchError(ContainSubstring(name + " must not be negative")))
		},
		Entry("ShutdownTimeout", timeouts{shutdown: -time.Second}, "shutdown_timeout"),
		Entry("ForceStopTimeout", timeouts{forceStop: -time.Second}, "force_stop_timeout"),
		Entry("ReadHeaderTimeout", timeouts{readHeader: -time.Second}, "read_header_timeout"),
	)

	Context("loaded at deploy time", func() {
		const prefix = "transportcfg"
		var dir string

		BeforeEach(func() {
			// load replaces os.Args and the global flag set; restore them after.
			args, flags := os.Args, pflag.CommandLine
			DeferCleanup(func() {
				os.Args, pflag.CommandLine = args, flags
			})
			GinkgoT().Setenv("TRANSPORTCFG_NO_TLS", "true")
			dir = GinkgoT().TempDir()
		})

		load := func(conf *Configuration) error {
			// NewConfigLoader registers flags on the global flag set, so each
			// loader needs a new one.
			pflag.CommandLine = pflag.NewFlagSet(os.Args[0], pflag.ContinueOnError)
			loader := config.NewConfigLoader(prefix, config.WithLogger(log.Nop()), config.WithArgs("-c", dir))
			Expect(loader.RegisterConfig(conf)).To(Succeed())
			return loader.InitAndValidate()
		}

		It("reads environment variables", func() {
			t := GinkgoT()
			t.Setenv("TRANSPORTCFG_SHUTDOWN_TIMEOUT", "30s")
			t.Setenv("TRANSPORTCFG_FORCE_STOP_TIMEOUT", "2s")
			t.Setenv("TRANSPORTCFG_READ_HEADER_TIMEOUT", "500ms")

			conf := NewConfiguration()
			Expect(load(conf)).To(Succeed())
			Expect(timeoutsOf(conf)).To(Equal(timeouts{30 * time.Second, 2 * time.Second, 500 * time.Millisecond}))
		})

		It("reads a config file", func() {
			file := "shutdown_timeout: 30s\nforce_stop_timeout: 2s\nread_header_timeout: 500ms\n"
			Expect(os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(file), 0o600)).To(Succeed())

			conf := NewConfiguration()
			Expect(load(conf)).To(Succeed())
			Expect(timeoutsOf(conf)).To(Equal(timeouts{30 * time.Second, 2 * time.Second, 500 * time.Millisecond}))
		})

		It("keeps what the Configuration had when nothing is set", func() {
			conf := NewConfiguration()
			Expect(load(conf)).To(Succeed())
			Expect(timeoutsOf(conf)).To(Equal(defaultTimeouts))

			byHand := &Configuration{Hostname: "0.0.0.0", Port: "80"}
			Expect(load(byHand)).To(Succeed())
			Expect(timeoutsOf(byHand)).To(Equal(timeouts{}))
		})

		DescribeTable("rejects a negative value",
			func(env, field string) {
				GinkgoT().Setenv(env, "-1s")
				Expect(load(NewConfiguration())).To(MatchError(ContainSubstring("'" + field + "' failed on the 'min' tag")))
			},
			Entry("shutdown_timeout", "TRANSPORTCFG_SHUTDOWN_TIMEOUT", "shutdown_timeout"),
			Entry("force_stop_timeout", "TRANSPORTCFG_FORCE_STOP_TIMEOUT", "force_stop_timeout"),
			Entry("read_header_timeout", "TRANSPORTCFG_READ_HEADER_TIMEOUT", "read_header_timeout"),
		)
	})
})
