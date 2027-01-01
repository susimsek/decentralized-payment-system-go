package controller

import (
	"net/http"

	"github.com/gofiber/fiber/v3"
)

// requestAdmission bounds work in flight for API requests in this process.
func requestAdmission(limit int) fiber.Handler {
	slots := make(chan struct{}, limit)
	return func(c fiber.Ctx) error {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			return c.Next()
		default:
			c.Set("Retry-After", "1")
			return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
		}
	}
}
