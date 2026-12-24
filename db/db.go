package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/nojyerac/go-lib/log"
	"github.com/nojyerac/go-lib/tracing"
	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.7.0"
)

func NewDatabase(config *Configuration, opts ...Option) Database {
	o := &options{
		l: log.Nop(),
		t: tracing.TracerForPackage(),
	}
	for _, applyOpt := range opts {
		applyOpt(o)
	}
	return &database{
		driver:  config.Driver,
		connStr: config.DBConnStr,
		o:       o,
	}
}

// Database is the interface for managing a database connection
type Database interface {
	Open(context.Context) error
	Close() error
	Begin(context.Context) (Tx, error)
	DataInterface
}

type database struct {
	*data
	conn    *sqlx.DB
	driver  string
	connStr string
	o       *options
}

var _ = (&logrus.Logger{}).WithFields(logrus.Fields{})

// Open returns a db connection
func (db *database) Open(ctx context.Context) error {
	db.o.l.Debug("open connection")
	conn, err := sqlx.ConnectContext(ctx, db.driver, db.connStr)
	if err != nil {
		return err
	}
	db.conn = conn
	db.data = &data{eq: conn, o: db.o}
	if db.o.h != nil {
		db.o.h.Register("db_check", db.conn.PingContext)
	}
	return initMetrics(db)
}

// Close releases the connection
func (db *database) Close() error {
	db.o.l.Debug("close connection")
	var unregErr error
	if db.o.reg != nil {
		if err := db.o.reg.Unregister(); err != nil {
			unregErr = fmt.Errorf("unregister metrics callback: %w", err)
		}
		db.o.reg = nil
	}
	return errors.Join(unregErr, db.conn.Close())
}

// Begin starts a transaction
func (db *database) Begin(parentCtx context.Context) (txx Tx, err error) {
	ctx, deferFunc := db.start(parentCtx, "Begin", "", nil)
	defer func() { deferFunc(nil, err) }()
	db.o.l.Debug("begin transaction")
	tx, err := db.conn.BeginTxx(ctx, nil)
	if err != nil {
		return
	}
	txx = &transaction{
		data: &data{eq: tx, o: db.o},
		tx:   tx,
		o:    db.o,
	}
	return
}

// DataInterface is the interface for issuing SQL commands to a database
type DataInterface interface {
	Select(ctx context.Context, dest interface{}, query string, args ...interface{}) error
	Get(ctx context.Context, dest interface{}, query string, args ...interface{}) error
	Exec(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	Query(ctx context.Context, query string, args ...interface{}) (*sqlx.Rows, error)
}

type execerQueryer interface {
	sqlx.ExecerContext
	sqlx.QueryerContext
}

type data struct {
	eq execerQueryer
	o  *options
}

// isFailure reports whether err from op means the operation failed. sql.ErrNoRows
// (nothing matched) is a normal outcome of every operation. sql.ErrTxDone (the
// transaction is already over) is normal only for Rollback, as after a failed
// Commit; from any other operation it can mean the work did not happen.
func isFailure(op string, err error) bool {
	switch {
	case err == nil, errors.Is(err, sql.ErrNoRows):
		return false
	case errors.Is(err, sql.ErrTxDone):
		return op != "Rollback"
	default:
		return true
	}
}

// start begins the span and timer for an operation. The returned function must be
// called once the operation is over, with its result and error. Defer it inside a
// closure: `defer deferFunc(result, err)` would capture both before they are set.
func (d *data) start(
	parentCtx context.Context,
	op, query string,
	args []interface{},
) (ctx context.Context, deferFunc func(result interface{}, err error)) {
	logger := log.FromContext(parentCtx)
	ctx, span := d.o.t.Start(parentCtx, op)
	start := time.Now()
	deferFunc = func(result interface{}, err error) {
		latentcy := time.Since(start)
		failed := isFailure(op, err)
		if failed {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
		durationHistogram.Record(
			ctx,
			latentcy.Milliseconds(),
			metric.WithAttributes(semconv.DBOperationKey.String(op)),
		)
		logEntry := logger.WithFields(logrus.Fields{
			"db.operation": op,
			"db.latency":   latentcy,
			"db.query":     query,
			"db.args":      args,
			"db.result":    result,
		})
		switch {
		case failed:
			logEntry.WithError(err).Error("database operation failed")
		case err != nil:
			logEntry.WithError(err).Debug("database operation completed")
		default:
			logEntry.Debug("database operation succeeded")
		}
	}
	return ctx, deferFunc
}

func (d *data) Select(
	parentCtx context.Context,
	dest interface{},
	query string,
	args ...interface{},
) (err error) {
	ctx, deferFunc := d.start(parentCtx, "Select", query, args)
	defer func() { deferFunc(dest, err) }()
	err = sqlx.SelectContext(ctx, d.eq, dest, query, args...)
	return
}

func (d *data) Get(
	parentCtx context.Context,
	dest interface{},
	query string,
	args ...interface{},
) (err error) {
	ctx, deferFunc := d.start(parentCtx, "Get", query, args)
	defer func() { deferFunc(dest, err) }()
	err = sqlx.GetContext(ctx, d.eq, dest, query, args...)
	return
}

func (d *data) Exec(
	parentCtx context.Context,
	query string,
	args ...interface{},
) (res sql.Result, err error) {
	ctx, deferFunc := d.start(parentCtx, "Exec", query, args)
	defer func() { deferFunc(rowsAffected(res), err) }()
	res, err = d.eq.ExecContext(ctx, query, args...)
	return
}

// rowsAffected is the loggable part of an Exec result; a sql.Result itself only
// holds driver internals. It is nil if there is no result or no row count.
func rowsAffected(res sql.Result) interface{} {
	if res == nil {
		return nil
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil
	}
	return n
}

func (d *data) Query(
	parentCtx context.Context,
	query string,
	args ...interface{},
) (rows *sqlx.Rows, err error) {
	ctx, deferFunc := d.start(parentCtx, "Query", query, args)
	// The rows are unread at this point, so there is no result to log.
	defer func() { deferFunc(nil, err) }()
	rows, err = d.eq.QueryxContext(ctx, query, args...)
	return
}

// Tx is the interface for managing a transaction
type Tx interface {
	Commit(context.Context) error
	Rollback(context.Context) error
	DataInterface
}

type transaction struct {
	*data
	tx *sqlx.Tx
	o  *options
}

func (t *transaction) Commit(ctx context.Context) (err error) {
	_, deferFunc := t.start(ctx, "Commit", "", nil)
	defer func() { deferFunc(nil, err) }()
	err = t.tx.Commit()
	return
}

func (t *transaction) Rollback(ctx context.Context) (err error) {
	_, deferFunc := t.start(ctx, "Rollback", "", nil)
	defer func() { deferFunc(nil, err) }()
	err = t.tx.Rollback()
	return
}
