package controller

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"
	"github.com/gofiber/fiber/v3"
	"github.com/susimsek/decentralized-payment-system-go/internal/message"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

const errorMessagePrefix = "error."

type Violation struct {
	Field      string `json:"field"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	messageKey string `json:"-"`
}

type Problem struct {
	Type       string      `json:"type"`
	Title      string      `json:"title"`
	Status     int         `json:"status"`
	Detail     string      `json:"detail"`
	Code       string      `json:"code"`
	Timestamp  time.Time   `json:"timestamp"`
	Violations []Violation `json:"violations,omitempty"`
}

func (p *Problem) Error() string             { return p.Detail }
func (p *Problem) GetStatus() int            { return p.Status }
func (p *Problem) ContentType(string) string { return "application/problem+json" }

func newProblem(status int, _ string) *Problem {
	code := problemCode(status)
	return &Problem{
		Type: "about:blank", Title: message.Text("en", errorMessagePrefix+code+".title"),
		Status: status, Detail: message.Text("en", errorMessagePrefix+code+".detail"),
		Code: code, Timestamp: time.Now().UTC(),
	}
}

func problemCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "BAD_REQUEST"
	case http.StatusPaymentRequired:
		return "PAYMENT_REQUIRED"
	case http.StatusTooManyRequests:
		return "TOO_MANY_REQUESTS"
	case http.StatusUnprocessableEntity:
		return "VALIDATION_ERROR"
	case http.StatusUnauthorized:
		return "UNAUTHORIZED"
	case http.StatusForbidden:
		return "FORBIDDEN"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusMethodNotAllowed:
		return "METHOD_NOT_ALLOWED"
	case http.StatusNotAcceptable:
		return "NOT_ACCEPTABLE"
	case http.StatusRequestTimeout:
		return "REQUEST_TIMEOUT"
	case http.StatusRequestEntityTooLarge:
		return "CONTENT_TOO_LARGE"
	case http.StatusUnsupportedMediaType:
		return "UNSUPPORTED_MEDIA_TYPE"
	case http.StatusConflict:
		return "CONFLICT"
	case http.StatusInternalServerError:
		return "INTERNAL_ERROR"
	case http.StatusServiceUnavailable:
		return "SERVICE_UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "GATEWAY_TIMEOUT"
	default:
		return "HTTP_" + strconv.Itoa(status)
	}
}

func localizeProblem(problem *Problem, ctx fiber.Ctx) {
	if problem.Status == http.StatusServiceUnavailable && ctx.GetRespHeader("Retry-After") == "" {
		ctx.Set("Retry-After", "1")
	}
	locale := message.Locale(ctx.Get(fiber.HeaderAcceptLanguage))
	ctx.Vary(fiber.HeaderAcceptLanguage)
	problem.Title = translatedOrHTTP(locale, problem.Code, "title")
	problem.Detail = translatedOrHTTP(locale, problem.Code, "detail")
	for index := range problem.Violations {
		problem.Violations[index].Message = message.Text(locale, problem.Violations[index].messageKey)
	}
}

func translatedOrHTTP(locale, code, part string) string {
	key := errorMessagePrefix + code + "." + part
	value := message.Text(locale, key)
	if value != key {
		return value
	}
	return message.Text(locale, errorMessagePrefix+"http."+part)
}

func validationCode(message string) string {
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "required"):
		return "REQUIRED"
	case strings.Contains(lower, "empty"):
		return "EMPTY"
	default:
		return "INVALID_VALUE"
	}
}

func validationMessageKey(code, field string) string {
	if field == "amountWei" && code == "AMOUNT_TOO_SMALL" {
		return "validation.payment.amountTooSmall"
	}
	if field == "amountWei" && code == "AMOUNT_TOO_LARGE" {
		return "validation.payment.amountTooLarge"
	}
	if code == "REQUIRED" {
		return "validation.required"
	}
	if code == "EMPTY" {
		return "validation.empty"
	}
	switch field {
	case "amountWei":
		return "validation.payment.amount"
	case "payerAddress", "recipientAddress":
		return "validation.payment.address"
	case "transactionHash":
		return "validation.payment.transactionHash"
	case "Idempotency-Key":
		return "validation.payment.idempotencyKey"
	default:
		return "validation.invalid"
	}
}

// Huma reports missing object properties at body level and puts the property name in the message.
func requiredBodyField(messageText string) string {
	prefix, suffix, ok := strings.Cut(validation.MsgExpectedRequiredProperty, "%s")
	if !ok {
		return ""
	}
	field, ok := strings.CutPrefix(messageText, prefix)
	if !ok {
		return ""
	}
	field, ok = strings.CutSuffix(field, suffix)
	if !ok {
		return ""
	}
	return field
}

func violationForError(err error) Violation {
	field, messageText := "request", err.Error()
	var value any
	var detailer huma.ErrorDetailer
	if errors.As(err, &detailer) && detailer.ErrorDetail() != nil {
		detail := detailer.ErrorDetail()
		value = detail.Value
		messageText = detail.Message
		field = strings.TrimPrefix(detail.Location, "body.")
		field = strings.TrimPrefix(field, "header.")
		field = strings.TrimPrefix(field, "path.")
		if field == "body" {
			if missing := requiredBodyField(messageText); missing != "" {
				field = missing
			}
		}
		if field == "" {
			field = "request"
		}
	}
	code := validationCode(messageText)
	code = amountValidationCode(field, code, value)
	key := validationMessageKey(code, field)
	return Violation{Field: field, Code: code, Message: message.Text("en", key), messageKey: key}
}

func amountValidationCode(field, code string, value any) string {
	if field != "amountWei" || code != "INVALID_VALUE" {
		return code
	}
	if amount, ok := value.(string); ok {
		if amountCode := service.AmountWeiValidationCode(amount); amountCode != "" {
			return amountCode
		}
	}
	return code
}

func duplicateViolation(violations []Violation, candidate Violation) bool {
	if candidate.Field != "amountWei" {
		return false
	}
	for _, previous := range violations {
		if previous.Field == candidate.Field && previous.Code == candidate.Code {
			return true
		}
	}
	return false
}

func init() {
	huma.NewError = func(status int, detail string, errs ...error) huma.StatusError {
		problem := newProblem(status, detail)
		if status < http.StatusBadRequest || status >= http.StatusInternalServerError {
			return problem
		}
		for _, err := range errs {
			if err == nil {
				continue
			}
			violation := violationForError(err)
			if !duplicateViolation(problem.Violations, violation) {
				problem.Violations = append(problem.Violations, violation)
			}
		}
		return problem
	}
}
