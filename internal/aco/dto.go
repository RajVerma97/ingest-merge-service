package aco

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
)

const (
	DefaultTenant = "sierra-vista"

	DatasetMembers = "members"
	DatasetClaims  = "claims"

	SourceMembers   = "members_api"
	SourceMembersV2 = "members_api_v2"
	SourceClaims    = "claims_api"
	SourceOutcome   = "outreach_outcome"

	SchemaV1 = "v1"
	SchemaV2 = "v2"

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

// memberRowV2 mirrors the Northstar v2 export shape; ingest translates it into
// the canonical internal memberRow so the merge and storage stay shared.
type memberRowV2 struct {
	MemberKey string `json:"member_key"`
	Name      struct {
		Given  string `json:"given"`
		Family string `json:"family"`
	} `json:"name"`
	Sex       string `json:"sex"`
	BirthYear *int   `json:"birth_year"`
	Lang      string `json:"lang"`
	Contact   *struct {
		Phone *string `json:"phone"`
	} `json:"contact"`
	AssignedCM string `json:"assigned_cm"`
	Risk       *struct {
		Score *float64 `json:"score"`
	} `json:"risk"`
	CareGaps  []string `json:"care_gaps"`
	LastTouch *struct {
		At      *string `json:"at"`
		Outcome *string `json:"outcome"`
	} `json:"last_touch"`
	Consent *struct {
		Outreach  string  `json:"outreach"`
		UpdatedAt *string `json:"updated_at"`
	} `json:"consent"`
	Vital *struct {
		DeceasedOn *string `json:"deceased_on"`
	} `json:"vital"`
	RecordUpdatedAt *string `json:"record_updated_at"`
}

// NormalizeMemberID canonicalises member identifiers: v2 says case is not
// guaranteed, so v1 and v2 rows for the same person must merge under one key.
func NormalizeMemberID(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

type memberRowV2Meta struct {
	RecordUpdatedAt  time.Time
	ConsentEventTime time.Time
}

// toCanonical translates one v2 row into the internal v1-shaped memberRow so
// both versions share the same merge rules and storage. Empty/null v2 values
// stay empty so they never overwrite a populated v1 value.
func (r memberRowV2) toCanonical() (memberRow, memberRowV2Meta, string) {
	var meta memberRowV2Meta
	var out memberRow
	out.MbrID = NormalizeMemberID(r.MemberKey)
	if out.MbrID == "" {
		return out, meta, "missing_member_key"
	}
	out.FirstName = strings.TrimSpace(r.Name.Given)
	out.LastName = strings.TrimSpace(r.Name.Family)
	out.Sex = strings.TrimSpace(r.Sex)
	out.BirthYear = r.BirthYear
	out.PreferredLanguage = strings.TrimSpace(r.Lang)
	if r.Contact != nil && r.Contact.Phone != nil {
		out.Phone = strings.TrimSpace(*r.Contact.Phone)
	}
	out.CareManager = strings.TrimSpace(r.AssignedCM)
	if out.CareManager == "" {
		return out, meta, "missing_care_manager"
	}
	if r.Risk == nil || r.Risk.Score == nil {
		return out, meta, "missing_risk_score"
	}
	out.RiskScore = r.Risk.Score
	out.OpenGaps = r.CareGaps
	if r.LastTouch != nil {
		if r.LastTouch.At != nil && strings.TrimSpace(*r.LastTouch.At) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(*r.LastTouch.At))
			if err != nil {
				return out, meta, "invalid_last_contact_at"
			}
			v := t.UTC().Format(time.RFC3339)
			out.LastContactAt = &v
		}
		if r.LastTouch.Outcome != nil && strings.TrimSpace(*r.LastTouch.Outcome) != "" {
			v := strings.TrimSpace(*r.LastTouch.Outcome)
			out.LastContactOutcome = &v
		}
	}
	switch {
	case r.Consent == nil || strings.TrimSpace(r.Consent.Outreach) == "":
		out.OutreachConsent = "unknown"
	default:
		switch strings.ToUpper(strings.TrimSpace(r.Consent.Outreach)) {
		case "OPT_IN":
			out.OutreachConsent = "granted"
		case "OPT_OUT":
			out.OutreachConsent = "revoked"
		case "NOT_RECORDED":
			out.OutreachConsent = "unknown"
		default:
			return out, meta, "invalid_outreach_consent"
		}
	}
	if r.RecordUpdatedAt == nil || strings.TrimSpace(*r.RecordUpdatedAt) == "" {
		return out, meta, "missing_record_updated_at"
	}
	ru, err := time.Parse(time.RFC3339, strings.TrimSpace(*r.RecordUpdatedAt))
	if err != nil {
		return out, meta, "invalid_record_updated_at"
	}
	meta.RecordUpdatedAt = ru.UTC()
	meta.ConsentEventTime = meta.RecordUpdatedAt
	if r.Consent != nil && r.Consent.UpdatedAt != nil && strings.TrimSpace(*r.Consent.UpdatedAt) != "" {
		ct, err := time.Parse(time.RFC3339, strings.TrimSpace(*r.Consent.UpdatedAt))
		if err != nil {
			return out, meta, "invalid_consent_updated_at"
		}
		meta.ConsentEventTime = ct.UTC()
	}
	if r.Vital != nil && r.Vital.DeceasedOn != nil && strings.TrimSpace(*r.Vital.DeceasedOn) != "" {
		d := strings.TrimSpace(*r.Vital.DeceasedOn)
		if _, err := time.Parse("2006-01-02", d); err != nil {
			return out, meta, "invalid_deceased_date"
		}
		out.DeceasedDate = &d
	}
	return out, meta, ""
}

type membersPageV1 struct {
	SnapshotDate string            `json:"snapshot_date"`
	Page         int               `json:"page"`
	PageSize     int               `json:"page_size"`
	TotalPages   int               `json:"total_pages"`
	Data         []json.RawMessage `json:"data"`
}

type membersPageV2 struct {
	SchemaVersion string            `json:"schema_version"`
	Page          int               `json:"page"`
	TotalPages    int               `json:"total_pages"`
	Members       []json.RawMessage `json:"members"`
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
	SchemaVersion    string     `json:"schema_version,omitempty"`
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

type reconciliationResponse struct {
	V1Members      int `json:"v1_members"`
	V2Members      int `json:"v2_members"`
	OverlapMembers int `json:"overlap_members"`
	V2OnlyMembers  int `json:"v2_only_members"`
	V1OnlyMembers  int `json:"v1_only_members"`
	V1RawRows      int `json:"v1_raw_rows"`
	V2RawRows      int `json:"v2_raw_rows"`
	GoldenMembers  int `json:"golden_members"`
	CareManagers   int `json:"care_managers"`
}

type adminStatusResponse struct {
	Tenant         string                 `json:"tenant"`
	Counts         countsResponse         `json:"counts"`
	Runs           []runResponse          `json:"runs"`
	CareManagers   []careManagerSummary   `json:"care_managers"`
	Rejections     []rejectionResponse    `json:"rejections,omitempty"`
	Reconciliation reconciliationResponse `json:"reconciliation"`
}
