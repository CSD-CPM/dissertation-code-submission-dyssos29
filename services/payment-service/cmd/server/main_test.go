package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLivenessEndpoint(t *testing.T) {
	request := httptest.NewRequest(
		http.MethodGet,
		"/health/live",
		nil,
	)

	recorder := httptest.NewRecorder()

	newHandler().ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, received %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	contentType :=
		recorder.Header().Get("Content-Type")

	if contentType != "application/json" {
		t.Fatalf(
			"expected application/json, received %q",
			contentType,
		)
	}
}

func TestReadinessWhenDatabaseIsDown(t *testing.T) {
	handler := newHandlerWithReadiness(func(_ context.Context) error {
		return errors.New("database unreachable")
	})
	request := httptest.NewRequest(http.MethodGet, "/health/ready", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, received %d", recorder.Code)
	}
}

func TestReadinessWhenDatabaseIsAvailable(t *testing.T) {
	handler := newHandlerWithReadiness(func(_ context.Context) error { return nil })
	request := httptest.NewRequest(http.MethodGet, "/health/ready", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, received %d", recorder.Code)
	}
}
