// Package fakesource serves synthetic, deliberately messy paginated exports.
//
// The data is entirely made up. It includes the failure modes real exports
// have: overlapping pages, repeated items, a transient 5xx, a stale record, a
// record with a missing field, and an invalid row with no record key.
package fakesource

import (
	"net/http"
	"strconv"
	"sync"

	"github.com/gin-gonic/gin"
)

type Options struct {
	// Flaky makes the first request for cursor "2" return 503, to exercise
	// client retries. Disabled by default for deterministic tests.
	Flaky bool
	// PageSize is used when the request has no limit query parameter.
	PageSize int
}

type item struct {
	Key       string
	UpdatedAt string
	Fields    map[string]string
}

var alphaItems = []item{
	{
		Key: "R-001", UpdatedAt: "2026-01-05T10:00:00Z",
		Fields: map[string]string{
			"display_name": "Avery Stone", "region": "north", "tier": "gold",
			"contact_email": "avery.stone@example.test",
		},
	},
	{
		Key: "R-002", UpdatedAt: "2026-01-04T09:00:00Z",
		Fields: map[string]string{"display_name": "Blake Rivera", "region": "north"},
	},
	{
		Key: "R-003", UpdatedAt: "2026-01-03T08:00:00Z",
		Fields: map[string]string{
			"display_name": "Casey Chen", "region": "south", "tier": "silver",
			"contact_email": "casey.chen@example.test",
		},
	},
	{
		Key: "R-004", UpdatedAt: "2026-01-02T07:00:00Z",
		Fields: map[string]string{"display_name": "Devon Patel", "region": "east", "tier": "gold"},
	},
	{
		Key: "R-005", UpdatedAt: "2026-01-01T06:00:00Z",
		Fields: map[string]string{
			"display_name": "Emery Brooks", "region": "west", "tier": "silver",
			"contact_email": "emery.brooks@example.test",
		},
	},
}

var betaItems = []item{
	{
		Key: "R-001", UpdatedAt: "2026-01-06T11:00:00Z",
		Fields: map[string]string{"display_name": "Avery Stone", "region": "south", "tier": "gold"},
	},
	{
		Key: "R-002", UpdatedAt: "2026-01-07T09:00:00Z",
		Fields: map[string]string{
			"display_name": "Blake Rivera", "contact_email": "blake.rivera@example.test",
		},
	},
	{
		// Older than alpha's R-003; beta wins on source priority.
		Key: "R-003", UpdatedAt: "2025-12-20T08:00:00Z",
		Fields: map[string]string{"display_name": "Casey Chen", "region": "south", "tier": "bronze"},
	},
	{
		Key: "R-006", UpdatedAt: "2026-01-08T05:00:00Z",
		Fields: map[string]string{
			"display_name": "Finley Grant", "region": "north", "tier": "gold",
			"contact_email": "finley.grant@example.test",
		},
	},
}

// NewHandler returns an http.Handler serving:
//
//	GET /health
//	GET /export/:source/:version?cursor=&limit=
//
// source is "alpha" or "beta"; version is "v1" or "v2".
func NewHandler(opts Options) http.Handler {
	if opts.PageSize <= 0 {
		opts.PageSize = 3
	}
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()

	var mu sync.Mutex
	flakyTripped := false

	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	r.GET("/export/:source/:version", func(c *gin.Context) {
		sourceName := c.Param("source")
		version := c.Param("version")
		if version != "v1" && version != "v2" {
			c.JSON(http.StatusNotFound, gin.H{"error": "unknown version"})
			return
		}
		var data []item
		switch sourceName {
		case "alpha":
			data = alphaItems
		case "beta":
			data = betaItems
		default:
			c.JSON(http.StatusNotFound, gin.H{"error": "unknown source"})
			return
		}

		cursor := c.Query("cursor")
		page := 1
		if cursor != "" {
			parsed, err := strconv.Atoi(cursor)
			if err != nil || parsed < 1 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid cursor"})
				return
			}
			page = parsed
		}

		if opts.Flaky && page == 2 {
			mu.Lock()
			shouldFail := !flakyTripped
			flakyTripped = true
			mu.Unlock()
			if shouldFail {
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "synthetic transient failure"})
				return
			}
		}

		pageSize := opts.PageSize
		if rawLimit := c.Query("limit"); rawLimit != "" {
			parsed, err := strconv.Atoi(rawLimit)
			if err != nil || parsed < 1 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid limit"})
				return
			}
			pageSize = parsed
		}

		// The last real item plus one trailing invalid item: every page set
		// exercises row-level rejection.
		total := len(data) + 1
		start := (page - 1) * pageSize
		if start >= total {
			c.JSON(http.StatusOK, envelope(version, nil, ""))
			return
		}
		end := min(start+pageSize, total)

		items := make([]any, 0, end-start+1)
		// Overlap: page 2+ repeats the previous page's last item.
		if page > 1 && start > 0 {
			items = append(items, renderItem(version, data[start-1]))
		}
		for i := start; i < end; i++ {
			if i < len(data) {
				items = append(items, renderItem(version, data[i]))
				continue
			}
			items = append(items, invalidItem(version))
		}

		next := ""
		if end < total {
			next = strconv.Itoa(page + 1)
		}
		c.JSON(http.StatusOK, envelope(version, items, next))
	})

	return r
}

func renderItem(version string, it item) any {
	if version == "v2" {
		return gin.H{"id": it.Key, "modified_at": it.UpdatedAt, "attributes": it.Fields}
	}
	return gin.H{"record_key": it.Key, "updated_at": it.UpdatedAt, "fields": it.Fields}
}

func invalidItem(version string) any {
	if version == "v2" {
		return gin.H{
			"modified_at": "2026-01-09T00:00:00Z",
			"attributes":  gin.H{"display_name": "Row Without A Key"},
		}
	}
	return gin.H{
		"updated_at": "2026-01-09T00:00:00Z",
		"fields":     gin.H{"display_name": "Row Without A Key"},
	}
}

func envelope(version string, items []any, next string) any {
	if version == "v2" {
		return gin.H{"payload": gin.H{"items": items, "page": gin.H{"next": next}}}
	}
	return gin.H{"items": items, "next_cursor": next}
}
