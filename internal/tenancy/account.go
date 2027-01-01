package tenancy

import "time"

type AccountDetails struct {
	Name            string
	ContactName     string
	ContactEmail    string
	ReviewReference string
	ReviewedBy      string
	ReviewedAt      time.Time
	Reason          string
	LiveEnabled     bool
}
