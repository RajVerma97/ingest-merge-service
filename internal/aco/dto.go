package aco

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
)

const (
	DefaultTenant = "sierra-vista"

	DatasetMembers = "members"
	DatasetClaims  = "claims"

	SourceMembers = "members_api"
	SourceClaims  = "claims_api"
	SourceOutcome = "outreach_outcome"

	StatusPending   = "PENDING"
	StatusRunning   = "RUNNING"
	StatusCompleted = "COMPLETED"
	StatusFailed    = "FAILED"

	MeasureYear = 2026

	maxErrorLength = 500
)

var (
	ErrTenantNotFound   = httpx.NewError(http.StatusNotFound, "TENANT_NOT_FOUND", "tenant not found")
	ErrMemberNotFound   = httpx.NewError(http.StatusNotFound, "MEMBER_NOT_FOUND", "member not found")
	ErrBadRequest       = httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "invalid request")
	ErrMemberSuppressed = httpx.NewError(http.StatusConflict, "MEMBER_SUPPRESSED", "member is suppressed (revoked consent or deceased); outreach outcomes cannot be logged")
)

// memberRow is the source export shape for one member (synthetic test data).
type memberRow struct {
	MbrID              string   `json:"mbr_id"`
	FirstName          string   `json:"first_name"`
	LastName           string   `json:"last_name"`
	Sex                string   `json:"sex"`
	BirthYear          *int     `json:"birth_year"`
	PreferredLanguage  string   `json:"preferred_language"`
	Phone              string   `json:"phone"`
	CareManager        string   `json:"care_manager"`
	RiskScore          *float64 `json:"risk_score"`
	OpenGaps           []string `json:"open_gaps"`
	LastContactAt      *string  `json:"last_contact_at"`
	LastContactOutcome *string  `json:"last_contact_outcome"`
	OutreachConsent    string   `json:"outreach_consent"`
	DeceasedDate       *string  `json:"deceased_date"`
}

type membersPage struct {
	SnapshotDate string            `json:"snapshot_date"`
	Page         int               `json:"page"`
	PageSize     int               `json:"page_size"`
	TotalPages   int               `json:"total_pages"`
	Data         []json.RawMessage `json:"data"`
}

type claimsPage struct {
	Data []json.RawMessage `json:"data"`
}

type claimRow struct {
	MbrID        string  `json:"mbr_id"`
	Code         string  `json:"code"`
	ServiceDate  string  `json:"service_date"`
	ReceivedDate *string `json:"received_date"`
	Note         string  `json:"note"`
}

type runResponse struct {
	ID               string     `json:"id"`
	Tenant           string     `json:"tenant"`
	Dataset          string     `json:"dataset"`
	Source           string     `json:"source"`
	Status           string     `json:"status"`
	RecordsReceived  int        `json:"records_received"`
	RecordsLanded    int        `json:"records_landed"`
	RecordsDuplicate int        `json:"records_duplicate"`
	RecordsRejected  int        `json:"records_rejected"`
	GoldenChanged    int        `json:"golden_changed"`
	LastError        string     `json:"last_error,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	CompletedAt      *time.Time `json:"completed_at,omitempty"`
	Replayed         bool       `json:"replayed,omitempty"`
}

type provenanceResponse struct {
	Field     string     `json:"field"`
	Source    string     `json:"source"`
	Value     any        `json:"value"`
	EventTime *time.Time `json:"event_time,omitempty"`
	Reason    string     `json:"reason"`
}

type outcomeRow struct {
	MbrID      string  `json:"mbr_id"`
	Outcome    string  `json:"outcome"`
	OccurredAt *string `json:"occurred_at"`
	Note       string  `json:"note"`
}

type outcomeResponse struct {
	ID         int64          `json:"id"`
	MbrID      string         `json:"mbr_id"`
	Outcome    string         `json:"outcome"`
	OccurredAt time.Time      `json:"occurred_at"`
	Note       string         `json:"note"`
	Duplicate  bool           `json:"duplicate,omitempty"`
	Member     *memberSummary `json:"member,omitempty"`
}

type logOutcomeInput struct {
	TenantSlug     string
	MbrID          string
	Outcome        string
	OccurredAt     *time.Time
	Note           string
	IdempotencyKey string
}

type claimResponse struct {
	Code         string  `json:"code"`
	ServiceDate  string  `json:"service_date"`
	ReceivedDate *string `json:"received_date,omitempty"`
	Note         string  `json:"note"`
	ClosesGap    bool    `json:"closes_gap"`
}

type memberResponse struct {
	ID                 string               `json:"id"`
	MbrID              string               `json:"mbr_id"`
	FirstName          string               `json:"first_name"`
	LastName           string               `json:"last_name"`
	Sex                string               `json:"sex"`
	BirthYear          *int                 `json:"birth_year,omitempty"`
	PreferredLanguage  string               `json:"preferred_language"`
	Phone              string               `json:"phone"`
	CareManager        string               `json:"care_manager"`
	RiskScore          float64              `json:"risk_score"`
	OpenGaps           []string             `json:"open_gaps"`
	SnapshotOpenGaps   []string             `json:"snapshot_open_gaps"`
	LastContactAt      *time.Time           `json:"last_contact_at,omitempty"`
	LastContactOutcome *string              `json:"last_contact_outcome,omitempty"`
	OutreachConsent    string               `json:"outreach_consent"`
	DeceasedDate       *string              `json:"deceased_date,omitempty"`
	Suppressed         bool                 `json:"suppressed"`
	SuppressionReasons []string             `json:"suppression_reasons"`
	Contactable        bool                 `json:"contactable"`
	WorklistEligible   bool                 `json:"worklist_eligible"`
	PriorityScore      float64              `json:"priority_score"`
	SnapshotDate       *string              `json:"snapshot_date,omitempty"`
	Version            int                  `json:"version"`
	UpdatedAt          time.Time            `json:"updated_at"`
	Provenance         []provenanceResponse `json:"provenance,omitempty"`
	Claims             []claimResponse      `json:"claims,omitempty"`
	Outcomes           []outcomeResponse    `json:"outcomes,omitempty"`
	Audit              []auditResponse      `json:"audit,omitempty"`
}

type auditResponse struct {
	Field     string     `json:"field"`
	OldValue  any        `json:"old_value,omitempty"`
	NewValue  any        `json:"new_value,omitempty"`
	Source    string     `json:"source"`
	EventTime *time.Time `json:"event_time,omitempty"`
	Reason    string     `json:"reason"`
	CreatedAt time.Time  `json:"created_at"`
}

type memberSummary struct {
	ID                 string     `json:"id"`
	MbrID              string     `json:"mbr_id"`
	FirstName          string     `json:"first_name"`
	LastName           string     `json:"last_name"`
	CareManager        string     `json:"care_manager"`
	RiskScore          float64    `json:"risk_score"`
	OpenGaps           []string   `json:"open_gaps"`
	OutreachConsent    string     `json:"outreach_consent"`
	DeceasedDate       *string    `json:"deceased_date,omitempty"`
	Suppressed         bool       `json:"suppressed"`
	SuppressionReasons []string   `json:"suppression_reasons"`
	Contactable        bool       `json:"contactable"`
	WorklistEligible   bool       `json:"worklist_eligible"`
	PriorityScore      float64    `json:"priority_score"`
	LastContactAt      *time.Time `json:"last_contact_at,omitempty"`
	LastContactOutcome *string    `json:"last_contact_outcome,omitempty"`
	Version            int        `json:"version"`
	UpdatedAt          time.Time  `json:"updated_at"`
	after              int64      // internal keyset cursor, never serialized
}

type listResponse struct {
	Items     []memberSummary `json:"items"`
	NextAfter *int64          `json:"next_after"`
}

type worklistItem struct {
	Rank            int        `json:"rank"`
	MbrID           string     `json:"mbr_id"`
	ID              string     `json:"id"`
	FirstName       string     `json:"first_name"`
	LastName        string     `json:"last_name"`
	CareManager     string     `json:"care_manager"`
	RiskScore       float64    `json:"risk_score"`
	OpenGaps        []string   `json:"open_gaps"`
	OutreachConsent string     `json:"outreach_consent"`
	PriorityScore   float64    `json:"priority_score"`
	LastContactAt   *time.Time `json:"last_contact_at,omitempty"`
	Reason          string     `json:"priority_reason"`
}

type worklistResponse struct {
	Tenant      string         `json:"tenant"`
	CareManager string         `json:"care_manager"`
	Count       int            `json:"count"`
	Items       []worklistItem `json:"items"`
}

type careManagerSummary struct {
	CareManager      string `json:"care_manager"`
	Members          int    `json:"members"`
	WorklistEligible int    `json:"worklist_eligible"`
	Suppressed       int    `json:"suppressed"`
}

type countsResponse struct {
	GoldenMembers     int `json:"golden_members"`
	WorklistEligible  int `json:"worklist_eligible"`
	Suppressed        int `json:"suppressed"`
	RawMemberRecords  int `json:"raw_member_records"`
	RawClaimRecords   int `json:"raw_claim_records"`
	MergeAuditRecords int `json:"merge_audit_records"`
	RejectedRecords   int `json:"rejected_records"`
	ImportRuns        int `json:"import_runs"`
}

type rejectionResponse struct {
	ID        int64     `json:"id"`
	RunID     string    `json:"run_id"`
	RowIndex  int       `json:"row_index"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

type adminStatusResponse struct {
	Tenant       string               `json:"tenant"`
	Counts       countsResponse       `json:"counts"`
	Runs         []runResponse        `json:"runs"`
	CareManagers []careManagerSummary `json:"care_managers"`
	Rejections   []rejectionResponse  `json:"rejections,omitempty"`
}
