package db

import (
	"errors"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/metric"
)

// failingRegistration satisfies metric.Registration (which has an unexported
// method) by embedding it, and overrides Unregister.
type failingRegistration struct {
	metric.Registration
	err error
}

func (f failingRegistration) Unregister() error {
	return f.err
}

var _ = Describe("Close", func() {
	newDB := func(reg metric.Registration) *database {
		mockDB, mock, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		mock.ExpectClose()
		return &database{
			conn: sqlx.NewDb(mockDB, "sqlmock"),
			o: &options{
				l:   logrus.New(),
				reg: reg,
			},
		}
	}

	It("returns the Unregister error and still closes the connection", func() {
		unregErr := errors.New("boom")
		db := newDB(failingRegistration{err: unregErr})
		err := db.Close()
		Expect(err).To(MatchError(ContainSubstring("unregister metrics callback")))
		Expect(errors.Is(err, unregErr)).To(BeTrue())
		Expect(db.o.reg).To(BeNil())
	})

	It("returns nil when Unregister succeeds", func() {
		db := newDB(failingRegistration{})
		Expect(db.Close()).To(Succeed())
		Expect(db.o.reg).To(BeNil())
	})
})
