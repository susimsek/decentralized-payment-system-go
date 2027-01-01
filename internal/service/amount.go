package service

// MaxAmountWei is the largest unsigned 256-bit integer, expressed in wei.
const MaxAmountWei = "115792089237316195423570985008687907853269984665640564039457584007913129639935"

// AmountWeiValidationCode returns a stable field code, or empty when valid.
// Decimal comparisons avoid converting or allocating a potentially huge integer.
func AmountWeiValidationCode(value string) string {
	if value == "" {
		return "INVALID_VALUE"
	}
	negative := value[0] == '-'
	digits := value
	if negative {
		digits = value[1:]
	}
	if !validAmountDigits(digits) {
		return "INVALID_VALUE"
	}
	if negative && digits == "0" {
		return "INVALID_VALUE"
	}
	if negative || digits == "0" {
		return "AMOUNT_TOO_SMALL"
	}
	if len(digits) > len(MaxAmountWei) || (len(digits) == len(MaxAmountWei) && digits > MaxAmountWei) {
		return "AMOUNT_TOO_LARGE"
	}
	return ""
}

func validAmountDigits(digits string) bool {
	if digits == "" || (len(digits) > 1 && digits[0] == '0') {
		return false
	}
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
