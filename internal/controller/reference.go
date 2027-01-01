package controller

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/gofiber/fiber/v3"
)

//go:embed reference.js
var referenceScript string

//go:embed reference.md
var referenceIntroduction string

// enhanceReference adds controls while keeping inline scripts restricted by CSP hash.
func enhanceReference(c fiber.Ctx) error {
	if err := c.Next(); err != nil {
		return err
	}
	if c.Method() != http.MethodGet || c.Path() != "/docs" || c.Response().StatusCode() != http.StatusOK {
		return nil
	}
	body := string(c.Response().Body())
	policy := c.GetRespHeader("Content-Security-Policy")
	if !strings.Contains(body, "</body>") || !strings.Contains(policy, "script-src ") {
		return nil
	}
	hash := sha256.Sum256([]byte(referenceScript))
	source := "script-src 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) + "' "
	c.Set("Content-Security-Policy", strings.Replace(policy, "script-src ", source, 1))
	return c.SendString(strings.Replace(body, "</body>", "<script>"+referenceScript+"</script>\n</body>", 1))
}
