package dbtarget

import (
	"context"
	"net"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQL Server migration transport", func() {
	It("interrupts a blocked write when cancellation cannot drain the connection", func() {
		client, server := net.Pipe()
		DeferCleanup(server.Close)
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		conn := closeAfterCancel(ctx, client, 25*time.Millisecond)
		DeferCleanup(conn.Close)
		result := make(chan error, 1)
		go func() {
			_, err := conn.Write([]byte("pending data"))
			result <- err
		}()
		Consistently(result, 25*time.Millisecond).ShouldNot(Receive())
		cancel()
		Eventually(result, time.Second).Should(Receive(HaveOccurred()))
	})
})
