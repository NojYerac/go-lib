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
	It("creates the trace file with mode 0600 and closes it on shutdown", func() {
		if _, err := os.Stat("/proc/self/fd"); err != nil {
			Skip("fd inspection requires /proc (Linux)")
		}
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
		errCh, cancel := runStarter(starter)
		defer cancel()
		Consistently(errCh, 100*time.Millisecond).ShouldNot(Receive())

		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0600)))

		_, span := tp.Tracer("tracing-test").Start(ctx, "span")
		span.End()
		Expect(openFDsFor(path)).To(BeNumerically(">", 0), "trace file should be open before shutdown")

		cancel()
		Eventually(errCh, 10*time.Second).Should(Receive(BeNil()))
		Expect(openFDsFor(path)).To(BeZero(), "trace file should be closed after Start returns")

		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("span"))
	})
})
