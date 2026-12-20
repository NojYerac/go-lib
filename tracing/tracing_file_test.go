package tracing_test

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/nojyerac/go-lib/tracing"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// openFDsFor counts this process's open file descriptors that point at path.
// It relies on /proc and is only meaningful on Linux.
func openFDsFor(path string) int {
	entries, err := os.ReadDir("/proc/self/fd")
	Expect(err).NotTo(HaveOccurred())
	count := 0
	for _, e := range entries {
		target, err := os.Readlink("/proc/self/fd/" + e.Name())
		if err == nil && target == path {
			count++
		}
	}
	return count
}

var _ = Describe("file exporter", func() {
	BeforeEach(func() {
		if _, err := os.Stat("/proc/self/fd"); err != nil {
			Skip("fd inspection requires /proc (Linux)")
		}
	})

	It("opens the trace file in Start and closes it when Start returns", func() {
		ctx := context.Background()
		// Resolve symlinks in the directory so the comparison against /proc matches.
		dir, err := filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		path := filepath.Join(dir, "trace.json")

		tp, starter := tracing.NewTracerProvider(&tracing.Configuration{
			ExporterType: exporterFile,
			FilePath:     path,
			SampleRatio:  1,
		})
		// Nothing is opened before Start.
		_, err = os.Stat(path)
		Expect(os.IsNotExist(err)).To(BeTrue(), "trace file must not exist before Start")
		Expect(openFDsFor(path)).To(BeZero())

		errCh, cancel := runStarter(starter)
		defer cancel()
		Consistently(errCh, 100*time.Millisecond).ShouldNot(Receive())

		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0600)))

		// Spans ended before Start has finished opening the exporter are dropped, so
		// end spans until one reaches the file. This waits on the file, not a sleep.
		Eventually(func() string {
			_, span := tp.Tracer("tracing-test").Start(ctx, "span")
			span.End()
			data, _ := os.ReadFile(path)
			return string(data)
		}, 5*time.Second, 10*time.Millisecond).Should(ContainSubstring("span"))
		Expect(openFDsFor(path)).To(BeNumerically(">", 0), "trace file should be open while Start runs")

		cancel()
		Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
		Expect(openFDsFor(path)).To(BeZero(), "trace file should be closed after Start returns")
	})

	It("returns the open error from Start when the trace file cannot be opened", func() {
		var starter tracing.Starter
		Expect(func() {
			_, starter = tracing.NewTracerProvider(&tracing.Configuration{
				ExporterType: exporterFile,
				// A directory cannot be opened for writing, so Start must fail.
				FilePath:    GinkgoT().TempDir(),
				SampleRatio: 1,
			})
		}).NotTo(Panic(), "a trace file that cannot be opened is reported by Start, not a panic")

		errCh, cancel := runStarter(starter)
		defer cancel()
		Eventually(errCh, 10*time.Second).Should(Receive(MatchError(ContainSubstring("opening trace file"))))
	})
})
