package db_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
	. "github.com/nojyerac/go-lib/db"
	"github.com/nojyerac/go-lib/health"
	"github.com/nojyerac/go-lib/log"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	testColID  = "id"
	testDriver = "sqlmock"
	testDSN    = "testDB"
)

type testRow struct {
	ID int `db:"id"`
}

var _ = Describe("Database", func() {
	var (
		conn       Database
		opCtx, ctx context.Context
		cancel     context.CancelFunc
		h          health.Checker
	)
	var _, sqlMock, err = sqlmock.NewWithDSN(testDSN, sqlmock.MonitorPingsOption(true))
	if err != nil {
		panic(err)
	}
	BeforeEach(func() {
		ctx, cancel = context.WithCancel(context.Background())
		config := NewConfiguration()
		config.Driver = testDriver
		config.DBConnStr = testDSN
		l := log.NewLogger(log.TestConfig)
		opCtx = log.WithLogger(ctx, l)

		sqlMock.ExpectPing()
		h = health.NewChecker(health.NewConfiguration())
		conn = NewDatabase(config, WithLogger(l), WithHealthChecker(h))
		Expect(conn.Open(ctx)).To(Succeed())
	})
	AfterEach(func() {
		Expect(sqlMock.ExpectationsWereMet()).To(Succeed())

		cancel()
	})
	Describe("healthChecker", func() {
		It("should ping the db", func() {
			sqlMock.ExpectPing()
			go func() {
				defer GinkgoRecover()
				Expect(h.Start(ctx)).To(Equal(context.Canceled))
			}()
			Expect(h.Passed()).To(BeTrue())
			Expect(h.String()).To(ContainSubstring("db_check"))
		})
	})
	Describe("Select", func() {
		var val []testRow
		BeforeEach(func() {
			sqlMock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{testColID}).AddRow(99))
			err = conn.Select(opCtx, &val, "SELECT")
		})
		It("should return a stub connection", func() {
			Expect(err).NotTo(HaveOccurred())
			Expect(val).To(HaveLen(1))
			Expect(val[0].ID).To(Equal(99))
		})
	})
	Describe("Get", func() {
		var val testRow
		BeforeEach(func() {
			sqlMock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{testColID}).AddRow(99))
			err = conn.Get(opCtx, &val, "SELECT")
		})
		It("should return a stub connection", func() {
			Expect(err).NotTo(HaveOccurred())
			Expect(val.ID).To(Equal(99))
		})
	})
	Describe("Exec", func() {
		var res sql.Result
		BeforeEach(func() {
			sqlMock.ExpectExec("SELECT").WillReturnResult(sqlmock.NewResult(99, 1))
			res, err = conn.Exec(opCtx, "SELECT")
		})
		It("should return a stub connection", func() {
			Expect(err).NotTo(HaveOccurred())
			Expect(res).NotTo(BeNil())
			Expect(res.LastInsertId()).To(Equal(int64(99)))
			Expect(res.RowsAffected()).To(Equal(int64(1)))
		})
	})
	Describe("Query", func() {
		var (
			rows *sqlx.Rows
			val  testRow
		)
		BeforeEach(func() {
			sqlMock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{testColID}).AddRow(99))
			rows, err = conn.Query(opCtx, "SELECT")
			Expect(err).NotTo(HaveOccurred())
			for rows.Next() {
				Expect(rows.StructScan(&val)).To(Succeed())
			}
		})
		It("should return a stub connection", func() {
			Expect(err).NotTo(HaveOccurred())
			Expect(val.ID).To(Equal(99))
		})
	})
	Describe("Begin", func() {
		var tx Tx
		BeforeEach(func() {
			sqlMock.ExpectBegin()
			tx, err = conn.Begin(opCtx)
		})
		It("Returns a Tx interface", func() {
			Expect(err).NotTo(HaveOccurred())
			Expect(tx).ToNot(BeNil())

			// prevent race condition by committing before other tests run
			sqlMock.ExpectCommit()
			Expect(tx.Commit(opCtx)).To(Succeed())
		})
		Describe("Commit", func() {
			It("issues a commit", func() {
				sqlMock.ExpectCommit()
				Expect(tx.Commit(ctx)).To(Succeed())
			})
		})
		Describe("Rollback", func() {
			It("issues a rollback", func() {
				sqlMock.ExpectRollback()
				Expect(tx.Rollback(ctx)).To(Succeed())
			})
		})
	})
	Describe("operation logging", func() {
		var (
			db    Database
			hook  *logtest.Hook
			spans *tracetest.SpanRecorder
			boom  = errors.New("boom")
		)
		BeforeEach(func() {
			spans = tracetest.NewSpanRecorder()
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
			DeferCleanup(func() { otel.SetTracerProvider(previous) })

			var logger *logrus.Logger
			logger, hook = logtest.NewNullLogger()
			logger.SetLevel(logrus.DebugLevel)
			opCtx = log.WithLogger(ctx, logger)

			config := NewConfiguration()
			config.Driver = testDriver
			config.DBConnStr = testDSN
			sqlMock.ExpectPing()
			db = NewDatabase(config)
			Expect(db.Open(ctx)).To(Succeed())
		})
		begin := func() Tx {
			sqlMock.ExpectBegin()
			tx, err := db.Begin(opCtx)
			Expect(err).NotTo(HaveOccurred())
			return tx
		}

		DescribeTable("reports a failed operation",
			func(op string, fail func() error) {
				Expect(fail()).To(MatchError(boom))

				entry := hook.LastEntry()
				Expect(entry.Level).To(Equal(logrus.ErrorLevel))
				Expect(entry.Message).To(Equal("database operation failed"))
				Expect(entry.Data).To(HaveKeyWithValue("db.operation", op))
				Expect(entry.Data).To(HaveKeyWithValue(logrus.ErrorKey, MatchError(boom)))

				ended := spans.Ended()
				span := ended[len(ended)-1]
				Expect(span.Name()).To(Equal(op))
				Expect(span.Status()).To(Equal(sdktrace.Status{Code: codes.Error, Description: "boom"}))
			},
			Entry("Select", "Select", func() error {
				sqlMock.ExpectQuery("SELECT").WillReturnError(boom)
				return db.Select(opCtx, &[]testRow{}, "SELECT")
			}),
			Entry("Get", "Get", func() error {
				sqlMock.ExpectQuery("SELECT").WillReturnError(boom)
				return db.Get(opCtx, &testRow{}, "SELECT")
			}),
			Entry("Exec", "Exec", func() error {
				sqlMock.ExpectExec("DELETE").WillReturnError(boom)
				_, err := db.Exec(opCtx, "DELETE")
				return err
			}),
			Entry("Query", "Query", func() error {
				sqlMock.ExpectQuery("SELECT").WillReturnError(boom)
				rows, err := db.Query(opCtx, "SELECT")
				Expect(rows).To(BeNil())
				return err
			}),
			Entry("Begin", "Begin", func() error {
				sqlMock.ExpectBegin().WillReturnError(boom)
				_, err := db.Begin(opCtx)
				return err
			}),
			Entry("Commit", "Commit", func() error {
				tx := begin()
				sqlMock.ExpectCommit().WillReturnError(boom)
				return tx.Commit(opCtx)
			}),
			Entry("Rollback", "Rollback", func() error {
				tx := begin()
				sqlMock.ExpectRollback().WillReturnError(boom)
				return tx.Rollback(opCtx)
			}),
		)

		DescribeTable("does not report a normal outcome as a failure",
			func(op string, expected error, run func() error) {
				// The caller gets the error unchanged.
				Expect(run()).To(BeIdenticalTo(expected))

				entry := hook.LastEntry()
				Expect(entry.Level).To(Equal(logrus.DebugLevel))
				Expect(entry.Message).To(Equal("database operation completed"))
				Expect(entry.Data).To(HaveKeyWithValue("db.operation", op))
				Expect(entry.Data).To(HaveKeyWithValue(logrus.ErrorKey, BeIdenticalTo(expected)))

				ended := spans.Ended()
				span := ended[len(ended)-1]
				Expect(span.Name()).To(Equal(op))
				Expect(span.Status().Code).To(Equal(codes.Unset))
			},
			Entry("Get with no matching row", "Get", sql.ErrNoRows, func() error {
				sqlMock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{testColID}))
				return db.Get(opCtx, &testRow{}, "SELECT")
			}),
			Entry("Rollback after a failed Commit", "Rollback", sql.ErrTxDone, func() error {
				tx := begin()
				sqlMock.ExpectCommit().WillReturnError(boom)
				Expect(tx.Commit(opCtx)).To(MatchError(boom))
				return tx.Rollback(opCtx)
			}),
		)

		rolledBack := func() Tx {
			tx := begin()
			sqlMock.ExpectRollback()
			Expect(tx.Rollback(opCtx)).To(Succeed())
			return tx
		}

		DescribeTable("reports ErrTxDone as a failure outside Rollback",
			func(op string, run func() error) {
				// The caller gets the error unchanged.
				Expect(run()).To(BeIdenticalTo(sql.ErrTxDone))

				entry := hook.LastEntry()
				Expect(entry.Level).To(Equal(logrus.ErrorLevel))
				Expect(entry.Message).To(Equal("database operation failed"))
				Expect(entry.Data).To(HaveKeyWithValue("db.operation", op))
				Expect(entry.Data).To(HaveKeyWithValue(logrus.ErrorKey, BeIdenticalTo(sql.ErrTxDone)))

				ended := spans.Ended()
				span := ended[len(ended)-1]
				Expect(span.Name()).To(Equal(op))
				Expect(span.Status()).To(Equal(sdktrace.Status{
					Code:        codes.Error,
					Description: sql.ErrTxDone.Error(),
				}))
			},
			Entry("Commit after the Begin context is canceled", "Commit", func() error {
				beginCtx, cancelBegin := context.WithCancel(opCtx)
				defer cancelBegin()
				sqlMock.ExpectBegin()
				tx, err := db.Begin(beginCtx)
				Expect(err).NotTo(HaveOccurred())

				// database/sql rolls back and discards the connection in the
				// background. Until the rollback, Commit returns context.Canceled
				// instead; waiting for the close too keeps it out of the next spec.
				sqlMock.ExpectRollback()
				sqlMock.ExpectClose()
				cancelBegin()
				Eventually(sqlMock.ExpectationsWereMet).Should(Succeed())
				return tx.Commit(opCtx)
			}),
			Entry("Select on a finished transaction", "Select", func() error {
				return rolledBack().Select(opCtx, &[]testRow{}, "SELECT")
			}),
			Entry("Get on a finished transaction", "Get", func() error {
				return rolledBack().Get(opCtx, &testRow{}, "SELECT")
			}),
			Entry("Exec on a finished transaction", "Exec", func() error {
				_, err := rolledBack().Exec(opCtx, "DELETE")
				return err
			}),
			Entry("Query on a finished transaction", "Query", func() error {
				rows, err := rolledBack().Query(opCtx, "SELECT")
				Expect(rows).To(BeNil())
				return err
			}),
		)

		DescribeTable("logs the result of an Exec",
			func(result driver.Result, logged types.GomegaMatcher) {
				sqlMock.ExpectExec("DELETE").WillReturnResult(result)
				_, err := db.Exec(opCtx, "DELETE")
				Expect(err).NotTo(HaveOccurred())
				Expect(hook.LastEntry().Message).To(Equal("database operation succeeded"))
				Expect(hook.LastEntry().Data).To(HaveKeyWithValue("db.result", logged))
				Expect(spans.Ended()[len(spans.Ended())-1].Status().Code).To(Equal(codes.Unset))
			},
			Entry("as the number of rows affected", sqlmock.NewResult(0, 3), Equal(int64(3))),
			Entry("as nil without a row count", sqlmock.NewErrorResult(errors.New("no count")), BeNil()),
		)
	})
	Describe("Close", func() {
		It("closes", func() {
			sqlMock.ExpectClose()
			Expect(conn.Close()).To(Succeed())
		})
	})

})
