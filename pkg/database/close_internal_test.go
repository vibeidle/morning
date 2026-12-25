package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
)

func TestClosePoolErrorsAndOwnership(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"empty", "writer-only", "shared", "separate"} {
		t.Run(mode, func(t *testing.T) {
			h := &Handle{}
			var connections []*closeErrorConn
			open := func() *sql.DB {
				conn := &closeErrorConn{err: errors.New("driver close failure")}
				connections = append(connections, conn)
				pool := sql.OpenDB(closeErrorConnector{conn: conn})
				if err := pool.PingContext(t.Context()); err != nil {
					t.Fatal(err)
				}
				return pool
			}
			if mode != "empty" {
				h.writer = open()
			}
			if mode == "shared" {
				h.reader = h.writer
			} else if mode == "separate" {
				h.reader = open()
			}
			err := h.Close()
			if mode == "empty" && err != nil {
				t.Fatal(err)
			}
			for _, conn := range connections {
				if !errors.Is(err, conn.err) {
					t.Errorf("Close must preserve each driver error: %v", err)
				}
			}
			if again := h.Close(); again != err {
				t.Errorf("repeated Close changed result: %v -> %v", err, again)
			}
		})
	}
}

// Only the driver's Close failure is substituted; sql.DB still owns pooling and closure.
type closeErrorConn struct {
	err error
}

func (c *closeErrorConn) Close() error {
	return c.err
}
func (c *closeErrorConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *closeErrorConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

type closeErrorConnector struct{ conn *closeErrorConn }

func (c closeErrorConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c closeErrorConnector) Driver() driver.Driver                        { return closeErrorDriver{} }

type closeErrorDriver struct{}

func (closeErrorDriver) Open(string) (driver.Conn, error) { return nil, errors.New("unused") }
