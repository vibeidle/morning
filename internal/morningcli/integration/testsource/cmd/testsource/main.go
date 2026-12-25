// Package main runs the test-only Channel source used by browser E2E.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

func main() {
	origin := flag.String("morning-origin", os.Getenv("TESTSOURCE_MORNING_ORIGIN"), "morning HTTP origin")
	port := flag.Int("port", envPort(), "control listener port on 127.0.0.1")
	flag.Parse()
	if *origin == "" {
		log.Fatal("testsource: --morning-origin or TESTSOURCE_MORNING_ORIGIN is required")
	}
	if *port < 1 || *port > 65535 {
		log.Fatalf("testsource: invalid port %d", *port)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	source := testsource.New()
	service, err := channel.New(channel.Config{
		MorningURL: *origin,
		Key:        os.Getenv("TESTSOURCE_MORNING_KEY"),
		Info: channelmodel.Info{
			ChannelType: testsource.ChannelType,
			AccountID:   testsource.AccountID,
			SelfID:      testsource.SelfID,
			DisplayName: testsource.DisplayName,
		},
	})
	if err != nil {
		log.Fatalf("testsource: %v", err)
	}
	source.SetReporter(func(ctx context.Context, events []channelmodel.Event) ([]channelmodel.EventResult, error) {
		return service.ReportEvents(ctx, events)
	})
	if err := source.Register(service); err != nil {
		log.Fatalf("testsource: register tools: %v", err)
	}

	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatalf("testsource: listen: %v", err)
	}
	server := &http.Server{Handler: source.Handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	runErr := make(chan error, 1)
	serviceDone := make(chan struct{})
	go func() {
		defer close(serviceDone)
		runErr <- service.Run(ctx)
	}()
	go func() { _ = server.Serve(listener) }()
	log.Printf("testsource: control on http://%s, morning %s", listener.Addr(), *origin)

	select {
	case <-ctx.Done():
	case err := <-runErr:
		if err != nil && ctx.Err() == nil {
			log.Printf("testsource: %v", err)
		}
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
	select {
	case <-serviceDone:
	case <-time.After(5 * time.Second):
	}
}

func envPort() int {
	raw := os.Getenv("TESTSOURCE_PORT")
	if raw == "" {
		return 18480
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 18480
	}
	return value
}
