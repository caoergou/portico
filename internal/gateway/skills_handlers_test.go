package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWellKnownAgentSkillsIndex(t *testing.T) {
	e := setup(t)

	// 1. Anonymous and OIDC-cookie callers must be rejected with 401 so discovery
	// disclosure is monotonically <= the least-privileged signed-in member (B1).
	anonReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	anonRec := httptest.NewRecorder()
	e.g.handleWellKnownAgentSkills(anonRec, anonReq)
	if anonRec.Code != http.StatusUnauthorized || anonRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 401 for anonymous request, got %d body=%s", anonRec.Code, anonRec.Body.String())
	}
	if cc := anonRec.Header().Get("Cache-Control"); strings.Contains(cc, "public") {
		t.Fatalf("unauthenticated response must not be publicly cacheable, got %q", cc)
	}

	// 2. Authenticated member without skill grant sees an empty scoped list and private cache-control.
	memberReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	memberReq.Header.Set("Authorization", "Bearer kb")
	memberRec := httptest.NewRecorder()
	e.g.handleWellKnownAgentSkills(memberRec, memberReq)
	var memberIdx wellKnownAgentSkillsIndex
	if err := json.Unmarshal(memberRec.Body.Bytes(), &memberIdx); err != nil {
		t.Fatal(err)
	}
	if memberRec.Code != http.StatusOK || !strings.Contains(memberRec.Header().Get("Cache-Control"), "private") || len(memberIdx.Skills) != 0 {
		t.Fatalf("unexpected unentitled member skills index: %d cc=%q %+v", memberRec.Code, memberRec.Header().Get("Cache-Control"), memberIdx)
	}

	// 3. Entitled caller receives scoped skills with exact sha256 digests and private ETag caching.
	req := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	req.Header.Set("Authorization", "Bearer ka")
	rec := httptest.NewRecorder()
	e.g.handleWellKnownAgentSkills(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatal("missing X-Tollarch-Request-Id header")
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "private") || strings.Contains(cc, "public") {
		t.Fatalf("expected private cache-control, got %q", cc)
	}
	if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Authorization") || !strings.Contains(vary, "Cookie") {
		t.Fatalf("expected Vary to cover auth headers and Cookie, got %q", vary)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag header")
	}

	var idx wellKnownAgentSkillsIndex
	if err := json.Unmarshal(rec.Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	if idx.Schema != agentSkillsDiscoverySchema || len(idx.Skills) != 1 {
		t.Fatalf("unexpected index: %+v", idx)
	}
	entry := idx.Skills[0]
	skill := e.g.skill("skill-demo")
	rawSkill, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(rawSkill)
	wantDigest := "sha256:" + hex.EncodeToString(wantSum[:])
	if entry.Name != "demo-skill" || entry.Type != "skill-md" ||
		entry.Description != "Use for demos." ||
		entry.URL != "http://tollarch.test/v1/skills/demo-skill/files/SKILL.md" ||
		entry.Digest != wantDigest {
		t.Fatalf("unexpected skill entry: %+v (want digest %s)", entry, wantDigest)
	}

	// Conditional ETag request returns 304 Not Modified without body.
	condReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	condReq.Header.Set("Authorization", "Bearer ka")
	condReq.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	e.g.handleWellKnownAgentSkills(condRec, condReq)
	if condRec.Code != http.StatusNotModified || condRec.Body.Len() != 0 {
		t.Fatalf("expected 304 empty body, got %d (%q)", condRec.Code, condRec.Body.String())
	}

	// Pre-populated middleware context principal avoids duplicate authentication (S4).
	aliceP, err := e.g.Access.Authenticate("ka")
	if err != nil {
		t.Fatal(err)
	}
	ctxReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	ctxReq = ctxReq.WithContext(context.WithValue(ctxReq.Context(), ctxKey{}, aliceP))
	ctxRec := httptest.NewRecorder()
	e.g.handleWellKnownAgentSkills(ctxRec, ctxReq)
	if ctxRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with context principal, got %d", ctxRec.Code)
	}

	// Invalid Bearer key returns 401; non-GET/HEAD returns 405.
	badKeyReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	badKeyReq.Header.Set("Authorization", "Bearer invalid-key")
	badKeyRec := httptest.NewRecorder()
	e.g.handleWellKnownAgentSkills(badKeyRec, badKeyReq)
	if badKeyRec.Code != http.StatusUnauthorized || badKeyRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 401 with request id, got %d", badKeyRec.Code)
	}

	postReq := httptest.NewRequest(http.MethodPost, "/.well-known/agent-skills/index.json", nil)
	postRec := httptest.NewRecorder()
	e.g.handleWellKnownAgentSkills(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 405 with request id, got %d", postRec.Code)
	}
}
