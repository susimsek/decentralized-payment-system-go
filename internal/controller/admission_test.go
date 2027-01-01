package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
)

func TestSourceIPBucket(t *testing.T) {
	for _, tc := range []struct{ input, expected string }{
		{"192.0.2.1", "192.0.2.1"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
		{"2001:db8:1234:5678::1", "2001:db8:1234:5678::/64"},
		{"2001:db8:1234:5678::abcd", "2001:db8:1234:5678::/64"},
		{"2001:db8:1234:5679::1", "2001:db8:1234:5679::/64"},
		{"fe80::1%en0", "fe80::/64"},
		{"invalid", ""},
		{"::", ""},
		{"0.0.0.0", ""},
		{"", ""},
	} {
		if got := sourceIPBucket(tc.input); got != tc.expected {
			t.Errorf("sourceIPBucket(%q) = %q; want %q", tc.input, got, tc.expected)
		}
	}
}

func TestRequestAdmissionLimitsConcurrentRequestsAndReleasesSlot(t *testing.T) {
	app := fiber.New()
	app.Use(requestAdmission(1))
	entered, release := make(chan struct{}), make(chan struct{})
	app.Get("/", func(c fiber.Ctx) error {
		close(entered)
		<-release
		return c.SendStatus(http.StatusOK)
	})
	result := make(chan int, 1)
	go func() {
		res, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
		if err != nil {
			result <- 0
			return
		}
		_ = res.Body.Close()
		result <- res.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not enter")
	}
	res, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	var problem Problem
	if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || problem.Code != "SERVICE_UNAVAILABLE" || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("overload = %d, %#v, %#v", res.StatusCode, problem, res.Header)
	}
	close(release)
	if status := <-result; status != http.StatusOK {
		t.Fatalf("first request = %d", status)
	}
	// An already released slot can admit a later request, even if the handler fails.
	later := fiber.New()
	admit := requestAdmission(1)
	later.Use(admit)
	later.Get("/", func(c fiber.Ctx) error { return fiber.ErrBadRequest })
	for range 2 {
		response, err := later.Test(httptest.NewRequest(http.MethodGet, "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("released slot: %d", response.StatusCode)
		}
	}
}
