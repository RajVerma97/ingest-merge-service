package aco

import (
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/gin-gonic/gin"
)

const (
	defaultLimit = 50
	maxLimit     = 200
)

// Handler exposes the tenant-scoped ACO API. Tenant is selected with the
// X-Tenant header or ?tenant= query parameter and defaults to the seeded
// sierra-vista tenant.
type Handler struct {
	service *Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func tenantFrom(c *gin.Context) string {
	if t := strings.TrimSpace(c.GetHeader("X-Tenant")); t != "" {
		return t
	}
	if t := strings.TrimSpace(c.Query("tenant")); t != "" {
		return t
	}
	return DefaultTenant
}

// IngestMembers ingests one members export page (JSON body).
func (h *Handler) IngestMembers(c *gin.Context) { h.ingest(c, DatasetMembers) }

// IngestClaims ingests the recent claims export (JSON body).
func (h *Handler) IngestClaims(c *gin.Context) { h.ingest(c, DatasetClaims) }

func (h *Handler) ingest(c *gin.Context, dataset string) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.Ingest")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	body, err := c.GetRawData()
	if err != nil {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "unable to read request body")
		return
	}
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if len(key) > 200 {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "Idempotency-Key is too long")
		return
	}
	schemaVersion := strings.TrimSpace(c.GetHeader("X-Schema-Version"))
	if schemaVersion == "" {
		schemaVersion = strings.TrimSpace(c.Query("schema_version"))
	}
	resp, replayed, err := h.service.Ingest(ctx, IngestInput{
		TenantSlug:     tenantFrom(c),
		Dataset:        dataset,
		SchemaVersion:  schemaVersion,
		IdempotencyKey: key,
		Body:           body,
	})
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	httpx.SuccessResponse(c, status, resp)
}

func (h *Handler) GetMember(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.GetMember")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	mbrID := strings.TrimSpace(c.Param("mbr_id"))
	if mbrID == "" {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "member id is required")
		return
	}
	resp, err := h.service.GetMember(ctx, tenantFrom(c), mbrID)
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

func (h *Handler) ListMembers(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.ListMembers")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	f := ListFilter{
		Tenant:      tenantFrom(c),
		CareManager: strings.TrimSpace(c.Query("care_manager")),
		Gap:         strings.TrimSpace(c.Query("gap")),
		Consent:     strings.TrimSpace(c.Query("consent")),
		Q:           strings.TrimSpace(c.Query("q")),
	}
	if raw := c.Query("after"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "after must be a non-negative integer")
			return
		}
		f.After = v
	}
	if raw := c.Query("suppressed"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "suppressed must be true or false")
			return
		}
		f.Suppressed = &v
	}
	if raw := c.Query("worklist_eligible"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "worklist_eligible must be true or false")
			return
		}
		f.Eligible = &v
	}
	if f.Consent != "" {
		f.Consent = strings.ToLower(f.Consent)
		switch f.Consent {
		case "granted", "revoked", "unknown":
		default:
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "consent must be granted, revoked or unknown")
			return
		}
	}
	if f.Gap != "" {
		f.Gap = strings.ToUpper(f.Gap)
		if !validGapCode(f.Gap) {
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "gap must be an alphanumeric measure code")
			return
		}
	}
	limit, ok := parseLimit(c, defaultLimit)
	if !ok {
		return
	}
	f.Limit = limit

	resp, err := h.service.ListMembers(ctx, f)
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

func validGapCode(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func parseLimit(c *gin.Context, def int) (int, bool) {
	raw := c.Query("limit")
	if raw == "" {
		return def, true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 || v > maxLimit {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "limit must be between 1 and 200")
		return 0, false
	}
	return v, true
}

func (h *Handler) Worklist(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.Worklist")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	limit, ok := parseLimit(c, defaultLimit)
	if !ok {
		return
	}
	resp, err := h.service.Worklist(ctx, tenantFrom(c), c.Query("care_manager"), limit)
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

func (h *Handler) CareManagers(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.CareManagers")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	items, err := h.service.CareManagers(ctx, tenantFrom(c))
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, gin.H{"items": items})
}

func (h *Handler) GetRun(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.GetRun")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	resp, err := h.service.GetRun(ctx, tenantFrom(c), strings.TrimSpace(c.Param("id")))
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

func (h *Handler) AdminStatus(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.AdminStatus")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	resp, err := h.service.AdminStatus(ctx, tenantFrom(c))
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

var adminTemplate = template.Must(template.New("admin").Funcs(template.FuncMap{
	"ts": func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.UTC().Format("2006-01-02 15:04:05 UTC")
	},
	"tsp": func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.UTC().Format("2006-01-02 15:04:05 UTC")
	},
}).Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Ingest admin · {{.Tenant}}</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; margin: 2rem; color: #1b1f24; }
  h1 { font-size: 1.35rem; margin: 0 0 .25rem; }
  p.sub { color: #57606a; margin: 0 0 1.5rem; }
  .cards { display: flex; flex-wrap: wrap; gap: .75rem; margin-bottom: 1.5rem; }
  .card { border: 1px solid #d0d7de; border-radius: 8px; padding: .75rem 1rem; min-width: 130px; }
  .card .n { font-size: 1.5rem; font-weight: 600; }
  .card .l { color: #57606a; font-size: .8rem; text-transform: uppercase; letter-spacing: .03em; }
  table { border-collapse: collapse; width: 100%; font-size: .88rem; }
  th, td { border-bottom: 1px solid #d0d7de; padding: .5rem .6rem; text-align: left; white-space: nowrap; }
  th { background: #f6f8fa; }
  code { font-size: .82rem; }
  .muted { color: #57606a; }
</style>
</head>
<body>
<h1>Ingest admin</h1>
<p class="sub">Tenant <code>{{.Tenant}}</code> · counts and ingest run metadata only · no member identifiers shown</p>

<div class="cards">
  <div class="card"><div class="n">{{.Counts.GoldenMembers}}</div><div class="l">Golden members</div></div>
  <div class="card"><div class="n">{{.Counts.WorklistEligible}}</div><div class="l">Worklist eligible</div></div>
  <div class="card"><div class="n">{{.Counts.Suppressed}}</div><div class="l">Suppressed</div></div>
  <div class="card"><div class="n">{{.Counts.RawMemberRecords}}</div><div class="l">Raw member rows</div></div>
  <div class="card"><div class="n">{{.Counts.RawClaimRecords}}</div><div class="l">Raw claims</div></div>
  <div class="card"><div class="n">{{.Counts.RejectedRecords}}</div><div class="l">Dead-lettered rows</div></div>
  <div class="card"><div class="n">{{.Counts.MergeAuditRecords}}</div><div class="l">Merge audit rows</div></div>
  <div class="card"><div class="n">{{.Counts.ImportRuns}}</div><div class="l">Import runs</div></div>
</div>

<h2 style="font-size:1.05rem">Ingest runs</h2>
<table>
<thead><tr><th>Run ID</th><th>Dataset</th><th>Schema</th><th>Status</th><th>Received</th><th>Landed</th><th>Duplicate</th><th>Rejected</th><th>Golden changed</th><th>Started</th><th>Completed</th></tr></thead>
<tbody>
{{range .Runs}}
<tr>
  <td><code>{{.ID}}</code></td>
  <td>{{.Dataset}}</td>
  <td>{{.SchemaVersion}}</td>
  <td>{{.Status}}</td>
  <td>{{.RecordsReceived}}</td>
  <td>{{.RecordsLanded}}</td>
  <td>{{.RecordsDuplicate}}</td>
  <td>{{.RecordsRejected}}</td>
  <td>{{.GoldenChanged}}</td>
  <td class="muted">{{ts .CreatedAt}}</td>
  <td class="muted">{{tsp .CompletedAt}}</td>
</tr>
{{else}}
<tr><td colspan="11" class="muted">No ingest runs yet.</td></tr>
{{end}}
</tbody>
</table>

<h2 style="font-size:1.05rem; margin-top:1.75rem">v1 / v2 reconciliation</h2>
<table>
<thead><tr><th>v1 members</th><th>v2 members</th><th>Overlap</th><th>v1 only</th><th>v2 only</th><th>v1 raw rows</th><th>v2 raw rows</th><th>Golden members</th><th>Care managers</th></tr></thead>
<tbody>
<tr>
  <td>{{.Reconciliation.V1Members}}</td>
  <td>{{.Reconciliation.V2Members}}</td>
  <td>{{.Reconciliation.OverlapMembers}}</td>
  <td>{{.Reconciliation.V1OnlyMembers}}</td>
  <td>{{.Reconciliation.V2OnlyMembers}}</td>
  <td>{{.Reconciliation.V1RawRows}}</td>
  <td>{{.Reconciliation.V2RawRows}}</td>
  <td>{{.Reconciliation.GoldenMembers}}</td>
  <td>{{.Reconciliation.CareManagers}}</td>
</tr>
</tbody>
</table>

<h2 style="font-size:1.05rem; margin-top:1.75rem">Care managers</h2>
<table>
<thead><tr><th>Care manager</th><th>Members</th><th>Worklist eligible</th><th>Suppressed</th></tr></thead>
<tbody>
{{range .CareManagers}}
<tr><td>{{.CareManager}}</td><td>{{.Members}}</td><td>{{.WorklistEligible}}</td><td>{{.Suppressed}}</td></tr>
{{else}}
<tr><td colspan="4" class="muted">No care managers yet.</td></tr>
{{end}}
</tbody>
</table>

<h2 style="font-size:1.05rem; margin-top:1.75rem">Dead-lettered rows (recent)</h2>
<table>
<thead><tr><th>Run ID</th><th>Row index</th><th>Reason</th><th>Logged at</th></tr></thead>
<tbody>
{{range .Rejections}}
<tr><td><code>{{.RunID}}</code></td><td>{{.RowIndex}}</td><td>{{.Reason}}</td><td class="muted">{{ts .CreatedAt}}</td></tr>
{{else}}
<tr><td colspan="4" class="muted">No rejected rows.</td></tr>
{{end}}
</tbody>
</table>

<p class="muted" style="margin-top:1.5rem">JSON: <a href="/v1/admin/status">/v1/admin/status</a> · Health: <a href="/health">/health</a> · Metrics: <a href="/metrics">/metrics</a></p>
</body>
</html>
`))

func (h *Handler) AdminView(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.AdminView")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	resp, err := h.service.AdminStatus(ctx, tenantFrom(c))
	if err != nil {
		var httpErr *httpx.Error
		if errors.As(err, &httpErr) {
			httpx.FailureResponse(c, err)
			return
		}
		httpx.WriteError(c, http.StatusInternalServerError, "INTERNAL", "unable to load admin status")
		return
	}
	c.Header("Content-Type", "text/html; charset=utf-8")
	if err := adminTemplate.Execute(c.Writer, resp); err != nil {
		if !c.Writer.Written() {
			httpx.WriteError(c, http.StatusInternalServerError, "INTERNAL", "unable to render admin view")
		}
	}
}

var homeTemplate = template.Must(template.New("home").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sierra Vista ACO — ingest-and-merge service</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; margin: 2rem auto; max-width: 760px; padding: 0 1.25rem; color: #1b1f24; line-height: 1.5; }
  h1 { font-size: 1.45rem; margin-bottom: .25rem; }
  p.sub { color: #57606a; margin-top: 0; }
  h2 { font-size: 1rem; margin-top: 1.75rem; }
  ul { padding-left: 1.2rem; }
  li { margin: .3rem 0; }
  code { background: #f6f8fa; padding: .1rem .3rem; border-radius: 4px; font-size: .88em; }
  .pill { display: inline-block; background: #dafbe1; color: #116329; border-radius: 999px; padding: .1rem .6rem; font-size: .8rem; font-weight: 600; }
  .muted { color: #57606a; font-size: .88rem; }
</style>
</head>
<body>
<h1>Sierra Vista ACO — ingest-and-merge service</h1>
<p class="sub"><span class="pill">running</span> &nbsp;Tenant scope: <code>sierra-vista</code> (default, or send <code>X-Tenant</code>)</p>

<h2>Reviewer entry points</h2>
<ul>
  <li><a href="/admin">Admin view (HTML)</a> — ingest run counters, golden counts, care-manager summary, dead-letter rows</li>
  <li><a href="/v1/admin/status">Admin status (JSON)</a></li>
  <li><a href="/health">Health</a> &nbsp;·&nbsp; <a href="/ready">Readiness</a> &nbsp;·&nbsp; <a href="/metrics">Prometheus metrics</a></li>
</ul>

<h2>Sample queries (seeded tenant)</h2>
<ul>
  <li><a href="/v1/members/SYN-M-885588">/v1/members/SYN-M-885588</a> — golden member + provenance + claims + outcomes + audit</li>
  <li><a href="/v1/members/SYN-M-990101">/v1/members/SYN-M-990101</a> — v2-only member merged from the v2 export</li>
  <li><a href="/v1/members?care_manager=Gomez%20L.">/v1/members?care_manager=Gomez L.</a> — search/filter</li>
  <li><a href="/v1/worklist?care_manager=Gomez%20L.">/v1/worklist?care_manager=Gomez L.</a> — prioritised worklist</li>
  <li><a href="/v1/care-managers">/v1/care-managers</a> — per-manager counts</li>
</ul>

<h2>Ingest</h2>
<p class="muted"><code>POST /v1/ingest/members</code> accepts both v1 and Northstar v2 member exports side by side (v2 is auto-detected; pin with <code>X-Schema-Version: v2</code>); <code>POST /v1/ingest/claims</code> accepts the claims export. Both take an optional <code>Idempotency-Key</code>; re-uploads are no-ops. See the README for curl examples.</p>

<p class="muted">Synthetic data only. PHI-shaped fields are never logged or placed in URLs. Free Render instance: first request after idle may take 30–60s.</p>
</body>
</html>
`))

// Home is a lightweight, DB-free service index for the base URL. Browsers get
// a small HTML landing page; API clients (no text/html Accept) get JSON.
func (h *Handler) Home(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.Home")
	defer span.End()
	c.Header("Cache-Control", "no-store")
	if strings.Contains(c.GetHeader("Accept"), "text/html") {
		c.Header("Content-Type", "text/html; charset=utf-8")
		_ = homeTemplate.Execute(c.Writer, nil)
		return
	}
	_ = ctx
	c.JSON(http.StatusOK, gin.H{
		"service": "sierra-vista-aco-ingest-merge",
		"status":  "ok",
		"tenant":  DefaultTenant,
		"endpoints": gin.H{
			"admin_html":     "/admin",
			"admin_status":   "/v1/admin/status",
			"health":         "/health",
			"ready":          "/ready",
			"metrics":        "/metrics",
			"members":        "/v1/members",
			"member_lookup":  "/v1/members/{mbr_id}",
			"worklist":       "/v1/worklist?care_manager={name}",
			"care_managers":  "/v1/care-managers",
			"ingest_members": "POST /v1/ingest/members",
			"ingest_claims":  "POST /v1/ingest/claims",
			"outcomes":       "POST /v1/outcomes",
		},
	})
}

// Ready is the readiness probe: it reports whether the service can reach its
// database (and therefore can serve requests).
func (h *Handler) Ready(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.Ready")
	defer span.End()
	if err := h.service.Ping(ctx); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable", "postgres": "down"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ready", "postgres": "ok"})
}

// LogOutcome persists an outreach outcome for a member.
func (h *Handler) LogOutcome(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "aco.Handler.LogOutcome")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	var req outcomeRow
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "request body must be valid JSON")
		return
	}
	mbrID := strings.TrimSpace(c.Param("mbr_id"))
	if mbrID == "" {
		mbrID = strings.TrimSpace(req.MbrID)
	}
	var occurred *time.Time
	if req.OccurredAt != nil && strings.TrimSpace(*req.OccurredAt) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.OccurredAt))
		if err != nil {
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "occurred_at must be RFC3339")
			return
		}
		occurred = &t
	}
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if len(key) > 200 {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "Idempotency-Key is too long")
		return
	}
	resp, replayed, err := h.service.LogOutcome(ctx, logOutcomeInput{
		TenantSlug: tenantFrom(c), MbrID: mbrID, Outcome: req.Outcome,
		OccurredAt: occurred, Note: req.Note, IdempotencyKey: key,
	})
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	status := http.StatusCreated
	if replayed || resp.Duplicate {
		status = http.StatusOK
	}
	httpx.SuccessResponse(c, status, resp)
}
