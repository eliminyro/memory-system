package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/pgvector/pgvector-go"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	apperr "github.com/eliminyro/memory-system/internal/errors"
	"github.com/eliminyro/memory-system/internal/models"
	"github.com/eliminyro/memory-system/internal/paging"
)

type SectionRepository struct {
	db *gorm.DB
}

func NewSectionRepository(db *gorm.DB) *SectionRepository {
	return &SectionRepository{db: db}
}

type SearchResult struct {
	SectionID      uuid.UUID  `json:"section_id"`
	DocumentID     uuid.UUID  `json:"document_id"`
	Heading        *string    `json:"heading,omitempty"`
	Content        string     `json:"content,omitempty"`
	Score          float64    `json:"score"`
	Tier           string     `json:"relevance,omitempty"` // high | standard | low — from match structure
	Category       string     `json:"category"`
	Subcategory    *string    `json:"subcategory,omitempty"`
	Slug           string     `json:"slug"`
	DocTitle       string     `json:"doc_title"`
	DocType        string     `json:"doc_type,omitempty"`
	VerifiedAt     *time.Time `json:"verified_at,omitempty"`
	SectionCreated time.Time  `json:"-"`
	// FlaggedAt/FlagReason: the content/event-driven needs-verification flag, from
	// SQL. FlaggedAt drives the Status overlay; FlagReason is served as-is.
	FlaggedAt  *time.Time `json:"-"`
	FlagReason *string    `json:"flag_reason,omitempty"`

	// Dormant marks a hit that came from the cold (archived) fallback pass; set by
	// the service layer, never SQL. ArchivesInDays is the advisory time-to-archive
	// for a flagged, non-prunable hit (nil otherwise); also service-computed.
	Dormant        bool `json:"dormant,omitempty"`
	ArchivesInDays *int `json:"archives_in_days,omitempty"`

	// Owning-tenant label (cross-tenant reads). TenantID comes from SQL; Name and
	// Type are resolved by the service layer for the distinct result tenants.
	TenantID   uuid.UUID `json:"tenant_id"`
	TenantName string    `json:"tenant_name,omitempty"`
	TenantType string    `json:"tenant_type,omitempty"`

	// Status is the content/event needs_verification overlay (set by the service
	// layer from FlaggedAt after fetch, not by SQL). Advisory — content is served.
	Status string `json:"status,omitempty"`

	// SnippetCentered is set only when search ran in snippet mode: true if the
	// window landed on a real lexical match, false for the leading-text fallback
	// (purely-semantic hit). Nil (omitted) when snippet mode is off.
	SnippetCentered *bool `json:"snippet_centered,omitempty"`

	// ViaLink is set only on follow_links results: the direct hit whose edge led here.
	ViaLink *ViaLink `json:"via_link,omitempty"`
}

// LinkedTier is the Tier of a follow_links result; its Score is always 0 (not
// comparable to direct scores), so score-sorting clients keep linked hits last.
const LinkedTier = "linked"

// ViaLink names the direct-hit document (as category/[subcategory/]slug) and the
// edge type through which a follow_links result was reached.
type ViaLink struct {
	DocumentPath string `json:"document_path"`
	EdgeType     string `json:"edge_type"`
}

// SearchParams groups the inputs for hybrid search.
type SearchParams struct {
	TenantIDs []uuid.UUID
	// GuestDocIDs are individually granted documents readable outside TenantIDs.
	GuestDocIDs []uuid.UUID
	Embedding   pgvector.Vector
	Query       string
	Category    *string
	Subcategory *string
	DocType     *string
	Limit       int
	// CandidatePool is the per-list SQL LIMIT (semantic + lexical) before fusion;
	// <= 0 falls back to defaultCandidatePool so direct callers stay sane.
	CandidatePool int
	// MMRLambda gates optional MMR diversity re-ranking; nil (default) leaves
	// HybridSearch byte-identical to the plain fused, score-sorted path.
	MMRLambda *float64
	// HiddenDocTypes are excluded from an unfiltered query (default_search=false),
	// suppressed when the caller names a Category or DocType filter (design D7).
	HiddenDocTypes []string
	// Tier selects the archive dimension: "" / TierAll / TierHot keep today's
	// non-archived filter; TierCold searches archived-only (the dormant fallback).
	Tier string
}

// Search tiers over the archive dimension. TierAll is the default (empty Tier)
// and reproduces the pre-tier behaviour — archived docs excluded, same as TierHot.
const (
	TierAll  = "all"
	TierHot  = "hot"
	TierCold = "cold"
)

// archivedFilter is the CTE predicate for a tier: cold = archived-only, every
// other value (incl. "" default) = non-archived, preserving legacy behaviour.
func archivedFilter(tier string) string {
	if tier == TierCold {
		return "d.archived_at IS NOT NULL"
	}
	return "d.archived_at IS NULL"
}

// readPredicate is the single document-visibility WHERE fragment (alias d) shared by
// HybridSearch and LinkedSections: tenant scope or guest grant, archive tier, the
// category/subcategory/doc_type filters, and the default_search exclusions (bypassed
// when a category or doc_type filter is named). Args follow the placeholders in order.
func readPredicate(tenants, guestDocs []uuid.UUID, category, subcategory, docType *string, hiddenDocTypes []string, tier string) (string, []any) {
	sql := fmt.Sprintf(`(d.tenant_id IN ? OR d.id IN ?)
			  AND %s
			  AND (?::text IS NULL OR d.category = ?)
			  AND (?::text IS NULL OR d.subcategory = ?)
			  AND (?::text IS NULL OR d.doc_type = ?)
			  AND (?::text IS NOT NULL OR ?::text IS NOT NULL OR d.doc_type <> ALL(?))`, archivedFilter(tier))
	return sql, []any{tenants, guestDocs, category, category, subcategory, subcategory, docType, docType, category, docType, nonNilArray(hiddenDocTypes)}
}

// Hybrid retrieval fusion constants (Reciprocal Rank Fusion).
const (
	rrfK                 = 60  // RRF damping constant (Cormack et al. 2009)
	vecOnlyFloor         = 0.4 // drop vector-only rows below this raw cosine (semantic noise)
	defaultCandidatePool = 20  // per-list SQL LIMIT fallback when SearchParams.CandidatePool <= 0
)

// nonNilArray coalesces a nil doc_type slice to a non-nil empty pq array, so a
// `doc_type <> ALL(?)` bind is '{}' (excludes nothing) — never NULL, which would
// exclude everything and fail closed.
func nonNilArray(dts []string) pq.StringArray {
	if dts == nil {
		return pq.StringArray{}
	}
	return pq.StringArray(dts)
}

// hybridRow is a raw candidate from the FULL OUTER JOIN (vector, lexical, or both).
// Fusion happens in Go (fuseHybrid) so it stays pure and unit-testable.
type hybridRow struct {
	SectionID      uuid.UUID  `gorm:"column:section_id"`
	DocumentID     uuid.UUID  `gorm:"column:document_id"`
	Heading        *string    `gorm:"column:heading"`
	Content        string     `gorm:"column:content"`
	VecSim         float64    `gorm:"column:vec_sim"`
	LexRank        float64    `gorm:"column:lex_rank"`
	HasVec         bool       `gorm:"column:has_vec"`
	HasLex         bool       `gorm:"column:has_lex"`
	Category       string     `gorm:"column:category"`
	Subcategory    *string    `gorm:"column:subcategory"`
	Slug           string     `gorm:"column:slug"`
	DocTitle       string     `gorm:"column:doc_title"`
	DocType        string     `gorm:"column:doc_type"`
	TenantID       uuid.UUID  `gorm:"column:tenant_id"`
	VerifiedAt     *time.Time `gorm:"column:verified_at"`
	FlaggedAt      *time.Time `gorm:"column:flagged_at"`
	FlagReason     *string    `gorm:"column:flag_reason"`
	SectionCreated time.Time  `gorm:"column:section_created"`
	// Embedding backs MMR re-ranking only; never copied onto SearchResult.
	Embedding pgvector.Vector `gorm:"column:embedding"`
}

// scoredRow pairs a fused SearchResult with its candidate embedding so the two
// travel together through sorting — fuseHybridScored is the only place both
// are known at once (SearchResult itself never carries the vector).
type scoredRow struct {
	result SearchResult
	emb    pgvector.Vector
}

// rrfContrib is a candidate's Reciprocal Rank Fusion contribution from one list.
func rrfContrib(rank int) float64 { return 1.0 / float64(rrfK+rank) }

// rrfRanks reconstructs a list's 1-based native ranks from the raw scores the SQL
// already returned: rows matching `has`, ordered by `val` desc (stable), keyed by
// SectionID.
func rrfRanks(rows []hybridRow, has func(hybridRow) bool, val func(hybridRow) float64) map[uuid.UUID]int {
	type rv struct {
		id  uuid.UUID
		val float64
	}
	list := make([]rv, 0, len(rows))
	for _, r := range rows {
		if has(r) {
			list = append(list, rv{r.SectionID, val(r)})
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].val != list[j].val {
			return list[i].val > list[j].val
		}
		return list[i].id.String() < list[j].id.String()
	})
	ranks := make(map[uuid.UUID]int, len(list))
	for i, e := range list {
		ranks[e.id] = i + 1
	}
	return ranks
}

// fusionTier labels a result from match structure, not a score cut: both-list is
// "high"; a single-list match is "standard" in the top half of the pool and "low"
// deeper. The top-half boundary tracks the configured poolSize.
func fusionTier(r hybridRow, vecRank, lexRank, poolSize int) string {
	if r.HasVec && r.HasLex {
		return "high"
	}
	rank := vecRank
	if r.HasLex {
		rank = lexRank
	}
	if rank <= poolSize/2 {
		return "standard"
	}
	return "low"
}

// fuseHybridScored fuses the semantic and lexical lists by Reciprocal Rank Fusion,
// gates vector-only noise, tiers by match structure, sorts desc — UNTRUNCATED.
// Returns results with embeddings aligned 1:1 (gated rows dropped) for applyMMR.
func fuseHybridScored(rows []hybridRow, poolSize int) ([]SearchResult, []pgvector.Vector) {
	kept := make([]hybridRow, 0, len(rows))
	for _, r := range rows {
		// Gate distant semantic-only neighbours; both-list and lexical-only survive.
		if r.HasVec && !r.HasLex && r.VecSim < vecOnlyFloor {
			continue
		}
		kept = append(kept, r)
	}

	vecRank := rrfRanks(kept, func(r hybridRow) bool { return r.HasVec }, func(r hybridRow) float64 { return r.VecSim })
	lexRank := rrfRanks(kept, func(r hybridRow) bool { return r.HasLex }, func(r hybridRow) float64 { return r.LexRank })

	scored := make([]scoredRow, len(kept))
	for i, r := range kept {
		vr, lr := vecRank[r.SectionID], lexRank[r.SectionID]
		var score float64
		if r.HasVec {
			score += rrfContrib(vr)
		}
		if r.HasLex {
			score += rrfContrib(lr)
		}
		scored[i] = scoredRow{
			result: SearchResult{
				SectionID:      r.SectionID,
				DocumentID:     r.DocumentID,
				Heading:        r.Heading,
				Content:        r.Content,
				Score:          score,
				Tier:           fusionTier(r, vr, lr, poolSize),
				Category:       r.Category,
				Subcategory:    r.Subcategory,
				Slug:           r.Slug,
				DocTitle:       r.DocTitle,
				DocType:        r.DocType,
				TenantID:       r.TenantID,
				VerifiedAt:     r.VerifiedAt,
				FlaggedAt:      r.FlaggedAt,
				FlagReason:     r.FlagReason,
				SectionCreated: r.SectionCreated,
			},
			emb: r.Embedding,
		}
	}

	// RRF ties are systematic (equal 1/(k+rank) across lists); break by SectionID so
	// result-set membership at the Limit boundary is stable, not SQL-row-order dependent.
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].result.Score != scored[j].result.Score {
			return scored[i].result.Score > scored[j].result.Score
		}
		return scored[i].result.SectionID.String() < scored[j].result.SectionID.String()
	})

	out := make([]SearchResult, len(scored))
	embs := make([]pgvector.Vector, len(scored))
	for i, s := range scored {
		out[i] = s.result
		embs[i] = s.emb
	}
	return out, embs
}

// fuseHybrid is the plain fuse-then-truncate path (MMR off) — a thin wrapper
// around fuseHybridScored that keeps its own signature stable for callers.
func fuseHybrid(rows []hybridRow, limit, poolSize int) []SearchResult {
	out, _ := fuseHybridScored(rows, poolSize)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// cosineSimilarity is the unit-normalized dot product of two embeddings. A
// zero-norm vector (e.g. a lexical-only candidate with no real embedding) is
// treated as maximally dissimilar — similarity 0, not an error.
func cosineSimilarity(a, b pgvector.Vector) float64 {
	av, bv := a.Slice(), b.Slice()
	if len(av) == 0 || len(av) != len(bv) {
		return 0
	}
	var dot, na, nb float64
	for i := range av {
		dot += float64(av[i]) * float64(bv[i])
		na += float64(av[i]) * float64(av[i])
		nb += float64(bv[i]) * float64(bv[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// applyMMR greedily re-ranks the fused, score-sorted, UNTRUNCATED scored list
// by maximizing lambda*relevance - (1-lambda)*maxCosineToSelected at each
// step (first pick has no penalty), then truncates to limit (limit<=0 means
// no truncation). embs[i] must be the embedding of scored[i] (aligned, same
// order as fuseHybridScored's output). lambda>=0.999 is an escape hatch that
// returns the score-sorted order truncated — identical to the default path.
// Every returned result is a member of scored (no fabrication), unique (no
// duplicates), with count = min(len(scored), limit).
func applyMMR(scored []SearchResult, embs []pgvector.Vector, lambda float64, limit, poolSize int) []SearchResult {
	if lambda >= 0.999 {
		out := scored
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		return out
	}

	// MMR is O(n²); bound the candidate set to the two pools (2*poolSize) so cost
	// tracks the configured pool without capping recall (SQL already yields <= this).
	maxCandidates := 2 * poolSize
	if maxCandidates <= 0 {
		maxCandidates = 2 * defaultCandidatePool
	}
	pool, poolEmbs := scored, embs
	if len(pool) > maxCandidates {
		pool, poolEmbs = pool[:maxCandidates], poolEmbs[:maxCandidates]
	}

	n := len(pool)
	k := n
	if limit > 0 && limit < n {
		k = limit
	}

	picked := make([]bool, n)
	maxSim := make([]float64, n) // running max cosine to already-selected, per candidate
	out := make([]SearchResult, 0, k)

	// Min-max normalize the pool's raw RRF Score into [0,1] so lambda balances
	// relevance against cosine diversity on one scale (an all-equal pool maps
	// every relevance to 1). Without this the tiny RRF range makes lambda inert.
	rel := make([]float64, n)
	if n > 0 {
		lo, hi := pool[0].Score, pool[0].Score
		for i := 1; i < n; i++ {
			if pool[i].Score < lo {
				lo = pool[i].Score
			}
			if pool[i].Score > hi {
				hi = pool[i].Score
			}
		}
		span := hi - lo
		for i := range pool {
			if span > 0 {
				rel[i] = (pool[i].Score - lo) / span
			} else {
				rel[i] = 1
			}
		}
	}

	for len(out) < k {
		best := -1
		var bestMMR float64
		for i := 0; i < n; i++ {
			if picked[i] {
				continue
			}
			mmr := lambda*rel[i] - (1-lambda)*maxSim[i]
			if best == -1 || mmr > bestMMR {
				best, bestMMR = i, mmr
			}
		}
		picked[best] = true
		out = append(out, pool[best])
		for i := 0; i < n; i++ {
			if picked[i] {
				continue
			}
			if sim := cosineSimilarity(poolEmbs[best], poolEmbs[i]); sim > maxSim[i] {
				maxSim[i] = sim
			}
		}
	}
	return out
}

// HybridSearch gathers vector and lexical candidates (scope-filtered, capped) via
// a FULL OUTER JOIN so lexical-only matches are recalled, then fuses them in Go.
// Scope filters run inside both CTEs, before ranking.
func (r *SectionRepository) HybridSearch(ctx context.Context, p SearchParams) ([]SearchResult, error) {
	p.Limit = paging.Clamp(p.Limit, paging.DefaultSearch)

	vec := p.Embedding.String()
	pool := p.CandidatePool
	if pool <= 0 {
		pool = defaultCandidatePool
	}

	scope, scopeArgs := readPredicate(p.TenantIDs, p.GuestDocIDs, p.Category, p.Subcategory, p.DocType, p.HiddenDocTypes, p.Tier)
	sql := fmt.Sprintf(`
		WITH semantic AS (
			SELECT s.id, s.document_id, s.heading, s.content, s.verified_at,
				   s.flagged_at, s.flag_reason,
				   s.created_at AS section_created, s.embedding,
				   1 - (s.embedding <=> ?::vector) AS vec_sim
			FROM sections s
			JOIN documents d ON d.id = s.document_id
			WHERE %s
			  AND s.embedding IS NOT NULL
			ORDER BY s.embedding <=> ?::vector, s.id
			LIMIT ?
		),
		keyword AS (
			SELECT s.id, s.document_id, s.heading, s.content, s.verified_at,
				   s.flagged_at, s.flag_reason,
				   s.created_at AS section_created, s.embedding,
				   ts_rank(s.tsv, plainto_tsquery('english', ?)) AS lex_rank
			FROM sections s
			JOIN documents d ON d.id = s.document_id
			WHERE %s
			  AND s.tsv @@ plainto_tsquery('english', ?)
			ORDER BY lex_rank DESC, s.id
			LIMIT ?
		)
		SELECT COALESCE(sem.id, kw.id)                       AS section_id,
			   COALESCE(sem.document_id, kw.document_id)     AS document_id,
			   COALESCE(sem.heading, kw.heading)             AS heading,
			   COALESCE(sem.content, kw.content)             AS content,
			   COALESCE(sem.vec_sim, 0)                      AS vec_sim,
			   COALESCE(kw.lex_rank, 0)                      AS lex_rank,
			   (sem.id IS NOT NULL)                          AS has_vec,
			   (kw.id IS NOT NULL)                           AS has_lex,
			   d.category, d.subcategory, d.slug, d.title    AS doc_title,
			   d.doc_type, d.tenant_id,
			   COALESCE(sem.verified_at, kw.verified_at)     AS verified_at,
			   COALESCE(sem.flagged_at, kw.flagged_at)       AS flagged_at,
			   COALESCE(sem.flag_reason, kw.flag_reason)     AS flag_reason,
			   COALESCE(sem.section_created, kw.section_created) AS section_created,
			   -- '[0]'::vector fallback: guards the Go-side pgvector.Vector scan
			   -- against a legacy NULL-embedding row (only sem is filtered
			   -- NOT NULL); norm-zero so cosineSimilarity treats it as 0 anyway.
			   COALESCE(sem.embedding, kw.embedding, '[0]'::vector) AS embedding
		FROM semantic sem
		FULL OUTER JOIN keyword kw ON kw.id = sem.id
		JOIN documents d ON d.id = COALESCE(sem.document_id, kw.document_id)
	`, scope, scope)

	args := slices.Concat([]any{vec}, scopeArgs, []any{vec, pool}, // semantic
		[]any{p.Query}, scopeArgs, []any{p.Query, pool}) // keyword

	var rows []hybridRow
	if err := r.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("hybrid search: %w", err)
	}
	if p.MMRLambda == nil {
		return fuseHybrid(rows, p.Limit, pool), nil
	}
	scored, embs := fuseHybridScored(rows, pool)
	return applyMMR(scored, embs, *p.MMRLambda, p.Limit, pool), nil
}

// LinkParams groups the inputs for LinkedSections.
type LinkParams struct {
	TenantIDs   []uuid.UUID
	GuestDocIDs []uuid.UUID
	// SeedDocIDs are the direct-hit documents, best first; ExcludeDocIDs are never returned.
	SeedDocIDs     []uuid.UUID
	ExcludeDocIDs  []uuid.UUID
	EdgeTypes      []string
	Embedding      pgvector.Vector
	Category       *string
	Subcategory    *string
	DocType        *string
	HiddenDocTypes []string
	Limit          int
}

// linkRow lists its columns explicitly: gorm skips the fields of an embedded
// unexported struct, which left every hybridRow column zero.
type linkRow struct {
	SectionID      uuid.UUID  `gorm:"column:section_id"`
	DocumentID     uuid.UUID  `gorm:"column:document_id"`
	Heading        *string    `gorm:"column:heading"`
	Content        string     `gorm:"column:content"`
	Category       string     `gorm:"column:category"`
	Subcategory    *string    `gorm:"column:subcategory"`
	Slug           string     `gorm:"column:slug"`
	DocTitle       string     `gorm:"column:doc_title"`
	DocType        string     `gorm:"column:doc_type"`
	TenantID       uuid.UUID  `gorm:"column:tenant_id"`
	VerifiedAt     *time.Time `gorm:"column:verified_at"`
	FlaggedAt      *time.Time `gorm:"column:flagged_at"`
	FlagReason     *string    `gorm:"column:flag_reason"`
	SectionCreated time.Time  `gorm:"column:section_created"`
	SeedPath       string     `gorm:"column:seed_path"`
	EdgeType       string     `gorm:"column:edge_type"`
}

func uuidStrings(ids []uuid.UUID) pq.StringArray {
	out := make(pq.StringArray, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

// LinkedSections returns, for documents one edge away (either direction) from the
// seeds, the section closest to the query embedding (first section when none has a
// vector). One query; scope, archive and doc_type filters match HybridSearch. Results
// are ordered by seed rank, then edge type; a doc reached by several seeds appears once.
func (r *SectionRepository) LinkedSections(ctx context.Context, p LinkParams) ([]SearchResult, error) {
	if len(p.SeedDocIDs) == 0 || len(p.EdgeTypes) == 0 || p.Limit <= 0 {
		return nil, nil
	}
	scope, scopeArgs := readPredicate(p.TenantIDs, p.GuestDocIDs, p.Category, p.Subcategory, p.DocType, p.HiddenDocTypes, TierHot)
	sql := fmt.Sprintf(`
		WITH seeds AS (
			SELECT sd.id, sd.ord FROM unnest(?::uuid[]) WITH ORDINALITY AS sd(id, ord)
		),
		links AS (
			SELECT e.target_document_id AS linked_id, e.source_document_id AS seed_id, e.edge_type
			FROM document_edges e
			WHERE e.source_document_id IN (SELECT id FROM seeds) AND e.edge_type = ANY(?)
			UNION ALL
			SELECT e.source_document_id, e.target_document_id, e.edge_type
			FROM document_edges e
			WHERE e.target_document_id IN (SELECT id FROM seeds) AND e.edge_type = ANY(?)
		),
		picked AS (
			SELECT DISTINCT ON (l.linked_id) l.linked_id, l.seed_id, l.edge_type, sd.ord
			FROM links l
			JOIN seeds sd ON sd.id = l.seed_id
			JOIN documents d ON d.id = l.linked_id
			WHERE %s
			  AND NOT (d.id = ANY(?::uuid[]))
			ORDER BY l.linked_id, sd.ord, l.edge_type
		)
		SELECT bs.id AS section_id, bs.document_id, bs.heading, bs.content,
			   d.category, d.subcategory, d.slug, d.title AS doc_title, d.doc_type, d.tenant_id,
			   bs.verified_at, bs.flagged_at, bs.flag_reason, bs.created_at AS section_created,
			   sdoc.category || '/' || COALESCE(sdoc.subcategory || '/', '') || sdoc.slug AS seed_path,
			   p.edge_type
		FROM picked p
		JOIN documents d ON d.id = p.linked_id
		JOIN documents sdoc ON sdoc.id = p.seed_id
		JOIN LATERAL (
			SELECT s.id, s.document_id, s.heading, s.content, s.embedding, s.verified_at,
				   s.flagged_at, s.flag_reason, s.created_at
			FROM sections s
			WHERE s.document_id = p.linked_id
			ORDER BY s.embedding <=> ?::vector NULLS LAST, s.ordinal, s.id
			LIMIT 1
		) bs ON true
		ORDER BY p.ord, p.edge_type, d.id
		LIMIT ?`, scope)
	vec := p.Embedding.String()
	args := slices.Concat([]any{uuidStrings(p.SeedDocIDs), pq.StringArray(p.EdgeTypes), pq.StringArray(p.EdgeTypes)},
		scopeArgs, []any{uuidStrings(p.ExcludeDocIDs), vec, p.Limit})
	var rows []linkRow
	if err := r.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("linked sections: %w", err)
	}
	out := make([]SearchResult, 0, len(rows))
	for _, row := range rows {
		out = append(out, SearchResult{
			SectionID: row.SectionID, DocumentID: row.DocumentID, Heading: row.Heading,
			Content: row.Content, Tier: LinkedTier, Category: row.Category,
			Subcategory: row.Subcategory, Slug: row.Slug, DocTitle: row.DocTitle,
			DocType: row.DocType, VerifiedAt: row.VerifiedAt, SectionCreated: row.SectionCreated,
			FlaggedAt: row.FlaggedAt, FlagReason: row.FlagReason, TenantID: row.TenantID,
			ViaLink: &ViaLink{DocumentPath: row.SeedPath, EdgeType: row.EdgeType},
		})
	}
	return out, nil
}

// Snippet highlight sentinels: PUA runes ts_headline wraps around matched terms.
// Their presence signals a centered match; absence signals the leading-text
// fallback. Shared with the service-side strip/detect helpers — single source.
const (
	SnippetStartSel = ""
	SnippetStopSel  = ""
)

// hlSnippet is the raw ts_headline scan row (text still carries the sentinels).
type hlSnippet struct {
	ID   uuid.UUID `gorm:"column:id"`
	Snip string    `gorm:"column:snip"`
}

// Snippets returns per-section ts_headline windows for the given section IDs,
// keyed by id. snippetChars sets the word budget (MaxWords ~= chars/6, floor 8);
// the d.tenant_id filter is defense-in-depth (IDs already came from a scoped
// result). Empty sectionIDs -> empty map, no query. Values still contain the PUA
// sentinels so the caller can detect centering before stripping.
func (r *SectionRepository) Snippets(ctx context.Context, tenantIDs []uuid.UUID, query string, sectionIDs []uuid.UUID, snippetChars int, guestDocs ...uuid.UUID) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(sectionIDs))
	if len(sectionIDs) == 0 {
		return out, nil
	}
	maxWords := snippetChars / 6
	if maxWords < 8 {
		maxWords = 8
	}
	opts := fmt.Sprintf("StartSel=%s, StopSel=%s, MaxWords=%d, MinWords=%d, ShortWord=3, MaxFragments=0, HighlightAll=FALSE",
		SnippetStartSel, SnippetStopSel, maxWords, maxWords/2)
	const sql = `
		SELECT s.id, ts_headline('english', s.content, plainto_tsquery('english', ?), ?) AS snip
		FROM sections s
		JOIN documents d ON d.id = s.document_id
		WHERE s.id IN ? AND (d.tenant_id IN ? OR d.id IN ?)`
	var rows []hlSnippet
	if err := r.db.WithContext(ctx).Raw(sql, query, opts, sectionIDs, tenantIDs, guestDocs).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("snippets: %w", err)
	}
	for _, row := range rows {
		out[row.ID] = row.Snip
	}
	return out, nil
}

type RelatedResult struct {
	DocumentID  uuid.UUID `json:"document_id"`
	Category    string    `json:"category"`
	Subcategory *string   `json:"subcategory,omitempty"`
	Slug        string    `json:"slug"`
	DocTitle    string    `json:"doc_title"`
	Similarity  float64   `json:"similarity"`

	// Owning-tenant label (cross-tenant reads). TenantID comes from SQL; Name and
	// Type are resolved by the service layer for the distinct result tenants.
	TenantID   uuid.UUID `json:"tenant_id"`
	TenantName string    `json:"tenant_name,omitempty"`
	TenantType string    `json:"tenant_type,omitempty"`
}

// GetRelated returns documents semantically related to documentID, restricted to
// the caller's readable tenant set (tenant_id IN tenantIDs) so no result can
// leak a tenant outside that set. The service layer computes tenantIDs via
// readScope/readableTenants and resolves the per-result tenant labels.
func (r *SectionRepository) GetRelated(ctx context.Context, tenantIDs []uuid.UUID, documentID uuid.UUID, limit int, guestDocs ...uuid.UUID) ([]RelatedResult, error) {
	limit = paging.Clamp(limit, paging.DefaultRelated)

	sql := `
		WITH target_avg AS (
			SELECT AVG(embedding) AS avg_embedding
			FROM sections
			WHERE document_id = ?
			  AND embedding IS NOT NULL
		),
		candidates AS (
			SELECT s.document_id,
				   1 - (s.embedding <=> (SELECT avg_embedding FROM target_avg)) AS similarity
			FROM sections s
			JOIN documents d ON d.id = s.document_id
			WHERE s.document_id != ?
			  AND (d.tenant_id IN ? OR d.id IN ?)
			  AND d.archived_at IS NULL
			  AND s.embedding IS NOT NULL
			  -- Target has no embedding => avg is NULL => every similarity NULL and
			  -- rows would rank arbitrarily; short-circuit to no candidates.
			  AND (SELECT avg_embedding FROM target_avg) IS NOT NULL
		)
		SELECT c.document_id, d.tenant_id, d.category, d.subcategory, d.slug, d.title AS doc_title,
			   AVG(c.similarity) AS similarity
		FROM candidates c
		JOIN documents d ON d.id = c.document_id
		GROUP BY c.document_id, d.tenant_id, d.category, d.subcategory, d.slug, d.title
		ORDER BY similarity DESC
		LIMIT ?
	`

	args := []any{documentID, documentID, tenantIDs, guestDocs, limit}

	var results []RelatedResult
	if err := r.db.WithContext(ctx).Raw(sql, args...).Scan(&results).Error; err != nil {
		return nil, fmt.Errorf("get related: %w", err)
	}
	return results, nil
}

func (r *SectionRepository) DeleteByDocumentID(ctx context.Context, tenantID, docID uuid.UUID) error {
	return r.db.WithContext(ctx).
		Where("document_id = ? AND "+sectionOwnedBy, docID, tenantID).
		Delete(&models.Section{}).Error
}

// sectionOwnedBy restricts a section write to documents of one tenant (one arg).
const sectionOwnedBy = `document_id IN (SELECT id FROM documents WHERE tenant_id = ?)`

// Delete removes one section of the tenant's documents, returning rows-affected so
// the caller can map 0 -> ErrNotFound.
func (r *SectionRepository) Delete(ctx context.Context, tenantID, id uuid.UUID) (int64, error) {
	result := r.db.WithContext(ctx).
		Where("id = ? AND "+sectionOwnedBy, id, tenantID).
		Delete(&models.Section{})
	return result.RowsAffected, result.Error
}

// CountByDocumentID returns how many sections a document currently has.
func (r *SectionRepository) CountByDocumentID(ctx context.Context, docID uuid.UUID) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&models.Section{}).
		Where("document_id = ?", docID).Count(&n).Error
	return n, err
}

func (r *SectionRepository) CreateBatch(ctx context.Context, sections []models.Section) error {
	if len(sections) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Create(&sections).Error
}

// CreateBatchNoEmbed inserts sections with a NULL embedding, for doc_types whose
// policy embed is false (no vector generated or stored).
func (r *SectionRepository) CreateBatchNoEmbed(ctx context.Context, sections []models.Section) error {
	if len(sections) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Omit("Embedding").Create(&sections).Error
}

// ListByDocumentID returns a document's sections ordered by ordinal.
func (r *SectionRepository) ListByDocumentID(ctx context.Context, docID uuid.UUID) ([]models.Section, error) {
	var sections []models.Section
	if err := r.db.WithContext(ctx).Where("document_id = ?", docID).Order("ordinal ASC").Find(&sections).Error; err != nil {
		return nil, err
	}
	return sections, nil
}

// UpdateSectionContent replaces one section's content, writing the embedding when
// withEmbed is set and NULLing it otherwise (embed=false doc_types).
func (r *SectionRepository) UpdateSectionContent(ctx context.Context, tenantID, id uuid.UUID, content string, embedding pgvector.Vector, withEmbed bool) error {
	updates := map[string]any{"content": content, "updated_at": time.Now()}
	if withEmbed {
		updates["embedding"] = embedding
	} else {
		updates["embedding"] = nil
	}
	res := r.db.WithContext(ctx).Model(&models.Section{}).
		Where("id = ? AND "+sectionOwnedBy, id, tenantID).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: section %s", apperr.ErrNotFound, id)
	}
	return nil
}

func (r *SectionRepository) Update(ctx context.Context, tenantID uuid.UUID, section *models.Section) error {
	return r.saveScoped(ctx, tenantID, section)
}

// UpdateOmitEmbedding saves a section's columns EXCEPT embedding, leaving the
// stored vector untouched (NULL for embed=false doc_types like prompts, whose
// zero-value would otherwise serialize to an invalid '[]' and surface in search).
func (r *SectionRepository) UpdateOmitEmbedding(ctx context.Context, tenantID uuid.UUID, section *models.Section) error {
	return r.saveScoped(ctx, tenantID, section, "Embedding")
}

// saveScoped writes every column of an existing section except omit, only when its
// document belongs to tenantID; 0 rows is ErrNotFound. Unlike gorm's Save it never
// inserts and never cascades to the Document association.
func (r *SectionRepository) saveScoped(ctx context.Context, tenantID uuid.UUID, section *models.Section, omit ...string) error {
	res := r.db.WithContext(ctx).Model(&models.Section{}).
		Where("id = ? AND "+sectionOwnedBy, section.ID, tenantID).
		Select("*").Omit(append(omit, clause.Associations)...).Updates(section)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: section %s", apperr.ErrNotFound, section.ID)
	}
	return nil
}

// GetByID resolves a section within the tenant's read set plus any individually
// granted guestDocs.
func (r *SectionRepository) GetByID(ctx context.Context, tenantID uuid.UUID, id uuid.UUID, guestDocs ...uuid.UUID) (*models.Section, error) {
	var section models.Section
	if err := r.db.WithContext(ctx).
		Joins("JOIN documents d ON d.id = sections.document_id").
		Where("(d.tenant_id IN ? OR d.id IN ?)", readTenants(tenantID), guestDocs).
		Preload("Document").
		First(&section, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: section %s", apperr.ErrNotFound, id)
		}
		return nil, err
	}
	return &section, nil
}

// MarkVerified sets verified_at = NOW() if the section belongs to one of the
// caller's accessible tenants. ErrNotFound if not in scope.
func (r *SectionRepository) MarkVerified(ctx context.Context, tenantID uuid.UUID, id uuid.UUID, guestDocs ...uuid.UUID) error {
	result := r.db.WithContext(ctx).
		Model(&models.Section{}).
		Where(`id = ? AND document_id IN (SELECT id FROM documents WHERE tenant_id IN ? OR id IN ?)`, id, readTenants(tenantID), guestDocs).
		Update("verified_at", gorm.Expr("NOW()"))
	if result.Error != nil {
		return fmt.Errorf("mark verified: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("%w: section %s", apperr.ErrNotFound, id)
	}
	return nil
}

// FlagSectionsByDoc sets the needs-verification flag on every section of the
// given documents (depends_on propagation flags all of a dependent's sections).
// System side-effect (no tenant predicate); docIDs come from scoped edges.
func (r *SectionRepository) FlagSectionsByDoc(ctx context.Context, docIDs []uuid.UUID, reason string, at time.Time) error {
	if len(docIDs) == 0 {
		return nil
	}
	const sql = `UPDATE sections SET flagged_at = ?, flag_reason = ? WHERE document_id IN ?`
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := NewDocumentRepository(tx).LockAscending(ctx, docIDs...); err != nil {
			return err
		}
		return tx.Exec(sql, at, reason, docIDs).Error
	})
	if err != nil {
		return fmt.Errorf("flag sections by doc: %w", err)
	}
	return nil
}

// ClearSectionFlag clears one section's needs-verification flag, after a re-verify.
func (r *SectionRepository) ClearSectionFlag(ctx context.Context, id uuid.UUID) error {
	const sql = `UPDATE sections SET flagged_at = NULL, flag_reason = NULL WHERE id = ?`
	if err := r.db.WithContext(ctx).Exec(sql, id).Error; err != nil {
		return fmt.Errorf("clear section flag: %w", err)
	}
	return nil
}

// FlaggedDocSummary rolls up one document's section flags: total sections, how
// many carry the needs-verification flag, and the latest flag time (the
// archive-gating section once every section is flagged).
type FlaggedDocSummary struct {
	DocumentID   uuid.UUID  `gorm:"column:document_id"`
	Total        int        `gorm:"column:total"`
	Flagged      int        `gorm:"column:flagged"`
	MaxFlaggedAt *time.Time `gorm:"column:max_flagged_at"`
}

// FlaggedSummaryByDocs returns the flag rollup per document for docIDs, for the
// advisory list warning. Empty docIDs -> empty map, no query.
func (r *SectionRepository) FlaggedSummaryByDocs(ctx context.Context, docIDs []uuid.UUID) (map[uuid.UUID]FlaggedDocSummary, error) {
	out := make(map[uuid.UUID]FlaggedDocSummary, len(docIDs))
	if len(docIDs) == 0 {
		return out, nil
	}
	const sql = `
		SELECT document_id, COUNT(*) AS total,
			   COUNT(flagged_at) AS flagged, MAX(flagged_at) AS max_flagged_at
		FROM sections
		WHERE document_id IN ?
		GROUP BY document_id`
	var rows []FlaggedDocSummary
	if err := r.db.WithContext(ctx).Raw(sql, docIDs).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("flagged summary by docs: %w", err)
	}
	for _, row := range rows {
		out[row.DocumentID] = row
	}
	return out, nil
}

// FlagChangedPaths flags each live section (scoped to tenantID) whose verify_hints
// reference a changed path — prefix match on the file part (before ':') of a hint.
// CASE coerces non-array hints to []. Best-effort; empty paths is a no-op.
func (r *SectionRepository) FlagChangedPaths(ctx context.Context, tenantID uuid.UUID, paths []string, reason string, at time.Time) (int64, error) {
	if len(paths) == 0 {
		return 0, nil
	}
	const match = `
		EXISTS (
			SELECT 1
			FROM jsonb_array_elements_text(
				   CASE WHEN jsonb_typeof(s.verify_hints) = 'array'
						THEN s.verify_hints ELSE '[]'::jsonb END
				 ) AS h(hint)
			JOIN unnest(?::text[]) AS p(path)
			  ON starts_with(split_part(h.hint, ':', 1), p.path)
		)`
	const selectDocs = `
		SELECT DISTINCT d.id
		FROM sections s
		JOIN documents d ON d.id = s.document_id
		WHERE d.tenant_id = ?
		  AND d.archived_at IS NULL
		  AND ` + match
	const update = `
		UPDATE sections s
		SET flagged_at = ?, flag_reason = ?
		FROM documents d
		WHERE s.document_id = d.id
		  AND d.tenant_id = ?
		  AND d.archived_at IS NULL
		  AND d.id IN ?
		  AND ` + match
	hints := pq.StringArray(paths)
	var affected int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var docIDs []uuid.UUID
		if err := tx.Raw(selectDocs, tenantID, hints).Scan(&docIDs).Error; err != nil {
			return err
		}
		if len(docIDs) == 0 {
			return nil
		}
		if err := NewDocumentRepository(tx).LockAscending(ctx, docIDs...); err != nil {
			return err
		}
		res := tx.Exec(update, at, reason, tenantID, docIDs, hints)
		affected = res.RowsAffected
		return res.Error
	})
	if err != nil {
		return 0, fmt.Errorf("flag changed paths: %w", err)
	}
	return affected, nil
}

// GaugeCount is one gauge cell: a per tenant × doc_type count feeding the metrics
// gauges (flagged sections, archived documents).
type GaugeCount struct {
	TenantID uuid.UUID `json:"tenant_id"`
	DocType  string    `json:"doc_type"`
	Count    int64     `json:"count"`
}

// CountFlaggedByTenant counts, per tenant × doc_type, live sections carrying the
// content/event needs-verification flag (flagged_at IS NOT NULL).
func (r *SectionRepository) CountFlaggedByTenant(ctx context.Context) ([]GaugeCount, error) {
	var rows []GaugeCount
	if err := r.db.WithContext(ctx).
		Table("sections AS s").
		Select("doc.tenant_id AS tenant_id, doc.doc_type AS doc_type, COUNT(*) AS count").
		Joins("JOIN documents doc ON doc.id = s.document_id").
		Where("s.flagged_at IS NOT NULL AND doc.archived_at IS NULL").
		Group("doc.tenant_id, doc.doc_type").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("count flagged sections: %w", err)
	}
	return rows, nil
}

// CountArchivedByTenant counts, per tenant × doc_type, archived documents
// (archived_at IS NOT NULL).
func (r *SectionRepository) CountArchivedByTenant(ctx context.Context) ([]GaugeCount, error) {
	var rows []GaugeCount
	if err := r.db.WithContext(ctx).
		Table("documents AS doc").
		Select("doc.tenant_id AS tenant_id, doc.doc_type AS doc_type, COUNT(*) AS count").
		Where("doc.archived_at IS NOT NULL").
		Group("doc.tenant_id, doc.doc_type").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("count archived documents: %w", err)
	}
	return rows, nil
}

// soonWindowDays is how close to its archive point a flagged section must be to
// count in the soon gauge (matches the doc view's "expire within 7 days" warning).
const soonWindowDays = 7

// CountSoonByTenant counts, per tenant × doc_type, live flagged sections whose
// archive point (flagged_at + grace) falls within the next soonWindowDays. cutoffs
// maps a non-prunable doc_type to its expiration_age_days grace.
func (r *SectionRepository) CountSoonByTenant(ctx context.Context, cutoffs map[string]int) ([]GaugeCount, error) {
	var out []GaugeCount
	for docType, days := range cutoffs {
		if days <= 0 {
			continue
		}
		var rows []GaugeCount
		if err := r.db.WithContext(ctx).
			Table("sections AS s").
			Select("doc.tenant_id AS tenant_id, doc.doc_type AS doc_type, COUNT(*) AS count").
			Joins("JOIN documents doc ON doc.id = s.document_id").
			Where("doc.doc_type = ? AND doc.archived_at IS NULL AND s.flagged_at IS NOT NULL", docType).
			Where("s.flagged_at + make_interval(days => ?) > NOW()", days).
			Where("s.flagged_at + make_interval(days => ?) - make_interval(days => ?) <= NOW()", days, soonWindowDays).
			Group("doc.tenant_id, doc.doc_type").
			Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("count soon sections (%s): %w", docType, err)
		}
		out = append(out, rows...)
	}
	return out, nil
}
