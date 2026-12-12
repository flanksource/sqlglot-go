package dbtarget

import (
	"context"
	"database/sql"
	"net"
	"sync"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

const sqlServerCancelGrace = 10 * time.Second

func openSQLServer(dsn string, lifetime context.Context) (*sql.DB, error) {
	config, err := msdsn.Parse(dsn)
	if err != nil {
		return nil, err
	}
	keepAlive := config.KeepAlive
	if keepAlive == 0 {
		keepAlive = 30 * time.Second
	}
	connector := mssql.NewConnectorConfig(config)
	connector.Dialer = sqlServerDialer{dialer: net.Dialer{KeepAlive: keepAlive}, lifetime: lifetime}
	return sql.OpenDB(connector), nil
}

type sqlServerDialer struct {
	dialer   net.Dialer
	lifetime context.Context
}

func (d sqlServerDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return closeAfterCancel(d.lifetime, conn, sqlServerCancelGrace), nil
}

type sqlServerConn struct {
	net.Conn
	closed chan struct{}
	stop   func() bool
	once   sync.Once
	err    error
}

// Let SQL Server acknowledge cancellation before interrupting a blocked read or write.
func closeAfterCancel(ctx context.Context, conn net.Conn, grace time.Duration) net.Conn {
	c := &sqlServerConn{Conn: conn, closed: make(chan struct{})}
	c.stop = context.AfterFunc(ctx, func() {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-c.closed:
		case <-timer.C:
			_ = c.closeTransport()
		}
	})
	return c
}

func (c *sqlServerConn) Close() error {
	c.stop()
	return c.closeTransport()
}

func (c *sqlServerConn) closeTransport() error {
	c.once.Do(func() {
		close(c.closed)
		c.err = c.Conn.Close()
	})
	return c.err
}
