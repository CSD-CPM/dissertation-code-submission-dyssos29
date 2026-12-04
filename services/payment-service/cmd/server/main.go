package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging"
	"github.com/jackc/pgx/v5/pgxpool"
)

const serviceName = "payment-service"

type healthResponse struct {
	Service string `json:"service"`
	Status  string `json:"status"`
}

func main() {
	if err := run(); err != nil {
		slog.Error("service stopped with an error", "service", serviceName, "error", err)
		os.Exit(1)
	}
}

func run() error {
	databaseURL := os.Getenv("PAYMENT_DATABASE_URL")
	if databaseURL == "" {
		return errors.New("PAYMENT_DATABASE_URL must be configured")
	}
	rabbitURL := os.Getenv("PAYMENT_RABBITMQ_URL")
	if rabbitURL == "" {
		return errors.New("PAYMENT_RABBITMQ_URL must be configured")
	}

	// The Payment database was provisioned during Cycle 1. River migrations
	// are run separately before service startup, never automatically here.
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 10*time.Second)
	dbPool, err := pgxpool.New(startupCtx, databaseURL)
	if err != nil {
		cancelStartup()
		return fmt.Errorf("configure Payment database: %w", err)
	}
	defer dbPool.Close()
	if err := dbPool.Ping(startupCtx); err != nil {
		cancelStartup()
		return fmt.Errorf("connect to Payment database: %w", err)
	}
	cancelStartup()

	riverClient, err := messaging.NewRiverClient(dbPool, rabbitURL)
	if err != nil {
		return fmt.Errorf("initialize River: %w", err)
	}
	// Use a non-signal context here: shutdown below stops River explicitly
	// after the HTTP server has stopped accepting new requests.
	if err := riverClient.Start(context.Background()); err != nil {
		return fmt.Errorf("start River (check schema migrations): %w", err)
	}

	// Initially disabled: the shared queue also contains order.accepted,
	// order.rejected and delivery.completed, which still need business handlers.
	consumerEnabled := os.Getenv("PAYMENT_ORDER_PLACED_CONSUMER_ENABLED") == "true"
	consumerCtx, consumerCancel := context.WithCancel(context.Background())
	consumerDone := make(chan struct{})
	consumerErrors := make(chan error, 1)
	if consumerEnabled {
		go func() {
			defer close(consumerDone)
			consumerErrors <- messaging.RunOrderPlacedConsumer(
				consumerCtx, dbPool, rabbitURL, messaging.PaymentEventsQueue)
		}()
	}

	port := os.Getenv("SERVER_PORT")
	if port == "" {
		port = "8080"
	}
	server := &http.Server{
		Addr: ":" + port,
		Handler: newHandlerWithReadiness(func(ctx context.Context) error {
			return dbPool.Ping(ctx)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serverError := make(chan error, 1)
	go func() {
		slog.Info("service started", "service", serviceName, "port", port)
		serverError <- server.ListenAndServe()
	}()

	shutdownSignal, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var serveErr error
	select {
	case err := <-serverError:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = fmt.Errorf("HTTP server failed: %w", err)
		}
	case <-shutdownSignal.Done():
		slog.Info("shutdown requested", "service", serviceName)
	case err := <-consumerErrors:
		if err != nil {
			serveErr = fmt.Errorf("Payment event consumer stopped: %w", err)
		}
	}

	consumerCancel()
	if consumerEnabled {
		select {
		case <-consumerDone:
		case <-time.After(5 * time.Second):
			slog.Warn("Payment event consumer did not stop within 5 seconds")
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// HTTP stops first; worker jobs may finish before the database pool closes.
	httpErr := server.Shutdown(shutdownCtx)
	riverErr := riverClient.Stop(shutdownCtx)
	if httpErr != nil {
		httpErr = fmt.Errorf("HTTP shutdown: %w", httpErr)
	}
	if riverErr != nil {
		riverErr = fmt.Errorf("River shutdown: %w", riverErr)
	}
	return errors.Join(serveErr, httpErr, riverErr)
}

// Keep the original constructor for existing foundation unit tests.
func newHandler() http.Handler {
	return newHandlerWithReadiness(nil)
}

// Liveness is process-local; readiness checks the Payment PostgreSQL dependency.
// Broker outages do not fail readiness because River stores pending jobs durably.
func newHandlerWithReadiness(checkDB func(context.Context) error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health/live", writeHealth)
	mux.HandleFunc("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		if checkDB == nil {
			writeHealth(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := checkDB(ctx); err != nil {
			writeHealthStatus(w, http.StatusServiceUnavailable, "DOWN")
			return
		}
		writeHealth(w, r)
	})
	return mux
}

func writeHealth(w http.ResponseWriter, _ *http.Request) {
	writeHealthStatus(w, http.StatusOK, "UP")
}

func writeHealthStatus(w http.ResponseWriter, httpStatus int, status string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatus)
	if err := json.NewEncoder(w).Encode(healthResponse{Service: serviceName, Status: status}); err != nil {
		slog.Error("failed to encode health response", "error", err)
	}
}
