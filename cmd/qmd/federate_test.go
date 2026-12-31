package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/config"
	"github.com/ba0f3/qmd-go/internal/store"
)

func TestFuseListsKeepsSingleIndexScores(t *testing.T) {
	one := []fusedHit{{Index: "public", Filepath: "qmd://pub/a.md", Score: 7.5}}
	got := fuseLists([][]fusedHit{one})
	if len(got) != 1 || got[0].Score != 7.5 {
		t.Fatalf("single list was altered: %+v", got)
	}
}

func TestFuseListsMergesByRankAcrossIndexes(t *testing.T) {
	pub := []fusedHit{
		{Index: "public", Filepath: "qmd://pub/a.md", Hash: "aaaaaa"},
		{Index: "public", Filepath: "qmd://pub/b.md", Hash: "bbbbbb"},
	}
	priv := []fusedHit{
		{Index: "private", Filepath: "qmd://priv/b.md", Hash: "bbbbbb"},
		{Index: "private", Filepath: "qmd://pub/a.md", Hash: "aaaaaa"},
	}
	got := fuseLists([][]fusedHit{pub, priv})
	// Four entries: the same path under two indexes is two documents, so the
	// index belongs in the key.
	if len(got) != 4 {
		t.Fatalf("got %d hits, want 4: %+v", len(got), got)
	}
	// Both rank-one entries tie at the normalized top.
	if got[0].Score != 1.0 || got[1].Score != 1.0 {
		t.Errorf("winner scores = %v, %v; want 1.0 each", got[0].Score, got[1].Score)
	}
	seen := make(map[string]bool)
	for _, h := range got {
		if h.Index == "" {
			t.Errorf("hit lost its index: %+v", h)
		}
		seen[h.Index+"|"+h.Filepath] = true
	}
	if len(seen) != 4 {
		t.Errorf("hits were merged across indexes: %+v", got)
	}

	// REQ-IDX-02 (docs/index-model.md): within one index, hits sharing a hash
	// merge even if hydrated at different alias paths.
	fts := []fusedHit{{Index: "public", Filepath: "qmd://pub/a.md", Hash: "aaaaaa"}}
	vec := []fusedHit{{Index: "public", Filepath: "qmd://pub/alias.md", Hash: "aaaaaa"}}
	if merged := fuseLists([][]fusedHit{fts, vec}); len(merged) != 1 {
		t.Fatalf("REQ-IDX-02: hybrid lists were not merged: %+v", merged)
	}
}

func TestFuseListsScoresFallWithRank(t *testing.T) {
	var list []fusedHit
	for i := 0; i < 5; i++ {
		list = append(list, fusedHit{
			Index: "public", Filepath: "qmd://pub/doc" + string(rune('a'+i)) + ".md",
			Hash: fmt.Sprintf("hash%02d", i),
		})
	}
	other := []fusedHit{{Index: "private", Filepath: "qmd://priv/x.md", Hash: "otherhash"}}
	got := fuseLists([][]fusedHit{list, other})
	for i := 1; i < len(got); i++ {
		if got[i].Score > got[i-1].Score {
			t.Fatalf("scores are not descending: %+v", got)
		}
	}
	if got[len(got)-1].Score <= 0 {
		t.Errorf("last hit scored %v", got[len(got)-1].Score)
	}
}

func TestReachableIndexesFollowGrants(t *testing.T) {
	body := `servers:
  /mcp: public
  /mcp/pub: public
  /mcp/private: private
auth:
  public: [/mcp, /mcp/pub]
  groups:
    hermes-private:
      allow: [/mcp, /mcp/pub, /mcp/private]
  keys:
    - hash: "` + hashKey("key") + `"
      group: hermes-private
`
	sc := parseYAML(t, body)

	anon := reachableIndexes(sc.Servers, sc, "")
	if len(anon) != 1 || anon[0] != "public" {
		t.Errorf("anonymous indexes = %v, want [public]", anon)
	}

	keyed := reachableIndexes(sc.Servers, sc, "key")
	if len(keyed) != 2 || keyed[0] != "private" || keyed[1] != "public" {
		t.Errorf("keyed indexes = %v, want [private public]", keyed)
	}

	// A key for another group reaches only the public indexes.
	other := parseYAML(t, `servers:
  /mcp: public
  /mcp/private: private
auth:
  public: [/mcp]
  groups:
    hr:
      allow: [/mcp]
  keys:
    - hash: "`+hashKey("hr-key")+`"
      group: hr
`)
	got := reachableIndexes(other.Servers, other, "hr-key")
	if len(got) != 1 || got[0] != "public" {
		t.Errorf("limited key indexes = %v, want [public]", got)
	}
}

func TestCatchAllMountSearchesGrantsOnly(t *testing.T) {
	body := `servers:
  /mcp: all
  /mcp/private: private
auth:
  public: [/mcp]
  groups:
    holder:
      allow: [/mcp, /mcp/private]
  keys:
    - hash: "` + hashKey("holder-key") + `"
      group: holder
`
	sc := parseYAML(t, body)

	if got := indexesForMount(sc.Servers, sc, "/mcp", ""); len(got) != 0 {
		t.Errorf("anonymous catchall = %v, want nothing (no public index mount)", got)
	}
	if got := indexesForMount(sc.Servers, sc, "/mcp", "holder-key"); len(got) != 1 || got[0] != "private" {
		t.Errorf("keyed catchall = %v, want [private]", got)
	}
	if got := indexesForMount(sc.Servers, sc, "/mcp/private", "holder-key"); len(got) != 1 || got[0] != "private" {
		t.Errorf("specific mount = %v, want [private]", got)
	}
}

func TestCatchAllMountStatusCodes(t *testing.T) {
	body := `servers:
  /mcp: all
  /mcp/private: private
auth:
  public: [/mcp]
  groups:
    holder:
      allow: [/mcp, /mcp/private]
  keys:
    - hash: "` + hashKey("live") + `"
      group: holder
    - hash: "` + hashKey("stale") + `"
      group: holder
      expires: 2020-01-01
`
	sc := parseYAML(t, body)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := authMiddleware(staticAuthState(sc), ok)

	call := func(path, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := call("/mcp", ""); rec.Code != http.StatusForbidden {
		t.Errorf("anonymous catchall with no public index = %d, want 403", rec.Code)
	}
	if rec := call("/mcp/private", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous private mount = %d, want 401", rec.Code)
	}
	rec := call("/mcp/private", "stale")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expired key = %d, want 401", rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "expired") {
		t.Errorf("expired key challenge = %q, want it to say the key expired", got)
	}
	if rec := call("/mcp", "live"); rec.Code != http.StatusOK {
		t.Errorf("keyed catchall = %d, want 200", rec.Code)
	}
	if rec := call("/mcp/private", "live"); rec.Code != http.StatusOK {
		t.Errorf("keyed specific mount = %d, want 200", rec.Code)
	}
}

func TestReloadKeepsStartupMounts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	p := filepath.Join(dir, "CONFIG.yml")
	startup := `servers:
  /mcp: all
  /mcp/hr: hr
  /mcp/pub: pub
auth:
  public: [/mcp/hr, /mcp/pub]
`
	if err := os.WriteFile(p, []byte(startup), 0o600); err != nil {
		t.Fatal(err)
	}
	sc, err := loadServerConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	h := authMiddleware(newAuthState(p, sc), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = indexesFromRequest(r)
	}))
	serve := func(path string) []string {
		got = nil
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil))
		return got
	}

	if indexes := serve("/mcp/hr"); len(indexes) != 1 || indexes[0] != "hr" {
		t.Fatalf("startup mount searched %v, want [hr]", indexes)
	}

	// Drop the mount from the file. The router still serves the path until a
	// restart, so it must keep hr rather than fall back to the default index.
	edited := `servers:
  /mcp: all
  /mcp/pub: pub
auth:
  public: [/mcp/hr, /mcp/pub]
`
	if err := os.WriteFile(p, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if indexes := serve("/mcp/hr"); len(indexes) != 1 || indexes[0] != "hr" {
		t.Fatalf("after removing the mount, /mcp/hr searched %v; want the startup index [hr]", indexes)
	}
}

func TestVSearchRefusesStaleModel(t *testing.T) {
	fakeEmbedBackend(t)
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	db := filepath.Join(dir, "x.sqlite")
	yml := "db_path: " + db + "\nembed_model: new-model\ncollections: {}\n"
	if err := os.WriteFile(filepath.Join(dir, "x.yml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureEmbeddingBlobTable(); err != nil {
		t.Fatal(err)
	}
	writeTestEmbeddings(t, st, "h", []store.EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}}, "old-model", time.Now())
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	sources, err := openSources([]string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSources(sources)

	_, err = runVectors(sources, "query", 5, 0, "")
	if err == nil {
		t.Fatal("a stale model produced results instead of an error")
	}
	var mm *modelMismatch
	if !errors.As(err, &mm) {
		t.Fatalf("error is not a model mismatch: %v", err)
	}
	for _, want := range []string{"old-model", "new-model", "--force"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestFindDocSkipsIndexesWithoutTheFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	makeIndex := func(name, collection, docPath string) {
		db := filepath.Join(dir, name+".sqlite")
		yml := "db_path: " + db + "\ncollections:\n  " + collection + ":\n    path: /tmp\n    pattern: \"*.md\"\n"
		if err := os.WriteFile(filepath.Join(dir, name+".yml"), []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := store.NewStore(db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if docPath == "" {
			return
		}
		now := time.Now()
		writeTestDoc(t, st, collection, docPath, "title", store.HashContent("body"), "body", now, now)
	}
	makeIndex("alpha", "alpha", "") // no documents at all
	makeIndex("beta", "beta", "report.md")

	sources, err := openSources([]string{"alpha", "beta"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSources(sources)

	src, collection, path, ok := findDoc(sources, "qmd://beta/report.md")
	if !ok || src.Name != "beta" || collection != "beta" || path != "report.md" {
		t.Fatalf("findDoc = %q %q %q %v, want beta/report.md in beta", src.Name, collection, path, ok)
	}
	if _, _, _, ok := findDoc(sources, "qmd://beta/missing.md"); ok {
		t.Error("a missing file resolved to an index that does not hold it")
	}
}

func TestHealthzIsExactPathOnly(t *testing.T) {
	sc := parseYAML(t, `servers:
  /: all
auth:
  public: [/]
`)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := authMiddleware(staticAuthState(sc), ok)

	for path, want := range map[string]int{
		"/healthz":   http.StatusOK,
		"/healthz/":  http.StatusNotFound,
		"/healthz/x": http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", path, rec.Code, want)
		}
	}
}

func vectorIndex(t *testing.T, dir, name string, docs []struct {
	collection, path string
	vec              []float32
}) indexSource {
	t.Helper()
	db := filepath.Join(dir, name+".sqlite")
	yml := "db_path: " + db + "\nembed_model: model\ncollections: {}\n"
	if err := os.WriteFile(filepath.Join(dir, name+".yml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.EnsureEmbeddingBlobTable(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, d := range docs {
		hash := store.HashContent(d.path)
		writeTestDoc(t, st, d.collection, d.path, d.path, hash, "body "+d.path, now, now)
		writeTestEmbeddings(t, st, hash, []store.EmbeddedChunk{{Pos: 0, Vec: d.vec}}, "model", now)
	}
	cfg, err := config.LoadConfigFor(name)
	if err != nil {
		t.Fatal(err)
	}
	return indexSource{Name: name, Store: st, Cfg: cfg}
}

func TestRunVectorsFiltersCollectionBeforeLimit(t *testing.T) {
	fakeEmbedBackend(t)
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	// Two docs of "hot" score exactly 1.0 and rank above the "cold" ones.
	docs := []struct {
		collection, path string
		vec              []float32
	}{
		{"hot", "hot/one.md", []float32{1, 0}},
		{"hot", "hot/two.md", []float32{1, 0}},
		{"cold", "cold/one.md", []float32{0.9, 0.43589}},
		{"cold", "cold/two.md", []float32{0.9, 0.43589}},
	}
	src := vectorIndex(t, dir, "v", docs)
	hits, err := runVectors([]indexSource{src}, "query", 2, 0, "cold")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("got %d hits, want the 2 cold ones: %+v", len(hits), hits)
	}
	for _, h := range hits {
		if h.Collection != "cold" {
			t.Errorf("collection filter returned %+v", h)
		}
	}
}

func TestRunHybridNoMatchIsNotAFailureWhenAnIndexIsBroken(t *testing.T) {
	fakeEmbedBackend(t)
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	good := vectorIndex(t, dir, "good", nil)
	bad := vectorIndex(t, dir, "bad", nil)
	if _, err := bad.Store.DB.Exec(`DROP TABLE documents_fts; CREATE TABLE documents_fts(x)`); err != nil {
		t.Fatal(err)
	}

	hits, err := runHybrid([]indexSource{good, bad}, "zzznomatch", 5, "", 0)
	if err != nil {
		t.Fatalf("a no-match query failed because another index is broken: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("got hits for a no-match query: %+v", hits)
	}
}

func TestMultiGetGlobCarriesIndex(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	now := time.Now()
	mk := func(name, collection, docPath string) indexSource {
		db := filepath.Join(dir, name+".sqlite")
		if err := os.WriteFile(filepath.Join(dir, name+".yml"),
			[]byte("db_path: "+db+"\ncollections: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := store.NewStore(db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		hash := store.HashContent(docPath)
		writeTestDoc(t, st, collection, docPath, docPath, hash, "body", now, now)
		cfg, err := config.LoadConfigFor(name)
		if err != nil {
			t.Fatal(err)
		}
		return indexSource{Name: name, Store: st, Cfg: cfg}
	}
	a := mk("alpha", "notes", "x.md")
	b := mk("beta", "notes", "x.md")

	var docs []docForMultiGet
	for _, src := range []indexSource{a, b} {
		docs = append(docs, multiGetByGlob(src, "*/*.md", 0, 1<<20)...)
	}
	if len(docs) != 2 {
		t.Fatalf("got %d docs", len(docs))
	}
	for _, d := range docs {
		if d.Index == "" {
			t.Errorf("glob result lost its index: %+v", d)
		}
		if !strings.HasPrefix(d.label(), d.Index+":qmd://") {
			t.Errorf("label = %q, want the index prefix", d.label())
		}
	}
}

func TestRunHybridFailsWhenTheOnlyIndexCannotAnswer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	db := filepath.Join(dir, "plain.sqlite")
	if err := os.WriteFile(filepath.Join(dir, "plain.yml"),
		[]byte("db_path: "+db+"\ncollections: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	// A document, no vector table (never embedded), and a broken full-text index.
	now := time.Now()
	hash := store.HashContent("plain")
	writeTestDoc(t, st, "c", "a.md", "a", hash, "plain body", now, now)
	if _, err := st.DB.Exec(`DROP TABLE documents_fts; CREATE TABLE documents_fts(x)`); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfigFor("plain")
	if err != nil {
		t.Fatal(err)
	}

	_, err = runHybrid([]indexSource{{Name: "plain", Store: st, Cfg: cfg}}, "anything", 5, "", 0)
	if err == nil {
		t.Fatal("a query where nothing could answer reported success")
	}
	if !strings.Contains(err.Error(), "documents_fts") {
		t.Errorf("error does not name the failure: %v", err)
	}
}

func TestResolveSourcesRefusesADirectoryOfUnbuiltIndexes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	for _, name := range []string{"a", "b"} {
		yml := "db_path: " + filepath.Join(dir, name+".sqlite") + "\ncollections: {}\n"
		if err := os.WriteFile(filepath.Join(dir, name+".yml"), []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolveSources(); err == nil {
		t.Fatal("two unbuilt indexes resolved to a working source set")
	}
}

func TestRunHybridReportsEveryFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	broken := func(name string) indexSource {
		db := filepath.Join(dir, name+".sqlite")
		if err := os.WriteFile(filepath.Join(dir, name+".yml"),
			[]byte("db_path: "+db+"\ncollections: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := store.NewStore(db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		if _, err := st.DB.Exec(`DROP TABLE documents_fts; CREATE TABLE documents_fts(x)`); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadConfigFor(name)
		if err != nil {
			t.Fatal(err)
		}
		return indexSource{Name: name, Store: st, Cfg: cfg}
	}
	one, two := broken("one"), broken("two")

	_, err := runHybrid([]indexSource{one, two}, "anything", 5, "", 0)
	if err == nil {
		t.Fatal("two broken indexes reported success")
	}
	for _, name := range []string{`"one"`, `"two"`} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention index %s: %v", name, err)
		}
	}
}

func TestResolveSourcesSkipsUnbuiltButKeepsBuilt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	built := filepath.Join(dir, "built.sqlite")
	st, err := store.NewStore(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for name, db := range map[string]string{"built": built, "unbuilt": filepath.Join(dir, "unbuilt.sqlite")} {
		yml := "db_path: " + db + "\ncollections: {}\n"
		if err := os.WriteFile(filepath.Join(dir, name+".yml"), []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sources, err := resolveSources()
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].Name != "built" {
		t.Fatalf("sources = %v, want only [built]", sources)
	}
	closeSources(sources)
}

func TestRunVectorsAnchorsCenteredSnippets(t *testing.T) {
	fakeEmbedBackend(t)
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	db := filepath.Join(dir, "v.sqlite")
	yml := "db_path: " + db + "\nembed_model: model\nsnippet_centering: true\ncollections: {}\n"
	if err := os.WriteFile(filepath.Join(dir, "v.yml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("filler line\n", 1000) + "the needle is here\n"
	pos := strings.Index(body, "needle")
	st, err := store.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now()
	hash := store.HashContent("doc")
	writeTestDoc(t, st, "c", "doc.md", "doc", hash, body, now, now)
	if err := st.EnsureEmbeddingBlobTable(); err != nil {
		t.Fatal(err)
	}
	writeTestEmbeddings(t, st, hash, []store.EmbeddedChunk{{Pos: pos, Vec: []float32{1, 0}}}, "model", now)

	sources, err := openSources([]string{"v"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSources(sources)
	hits, err := runVectors(sources, "query", 5, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits", len(hits))
	}
	if !hits[0].Centered || hits[0].Anchor != pos {
		t.Fatalf("hit anchor = %d centered = %v, want %d and true", hits[0].Anchor, hits[0].Centered, pos)
	}
	row := rowFromHit(hits[0], false, false)
	if !strings.Contains(row.Body, "needle") {
		t.Errorf("snippet missed the matched passage:\n%s", row.Body)
	}
	if row.StartLine < 900 {
		t.Errorf("start line = %d, want the anchor's line", row.StartLine)
	}
}

func TestRerankTopN(t *testing.T) {
	for _, tc := range []struct {
		name string
		val  string
		want int
	}{
		{"unset", "", 20},
		{"valid", "5", 5},
		{"invalid", "abc", 20},
		{"zero", "0", 20},
		{"negative", "-3", 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("QMD_RERANK_TOPN", tc.val)
			if got := rerankTopN(); got != tc.want {
				t.Errorf("rerankTopN(%q) = %d, want %d", tc.val, got, tc.want)
			}
		})
	}
}

func TestRerankHitsOrdersTopNAndTruncatesBodies(t *testing.T) {
	var gotReq struct {
		Model     string   `json:"model"`
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rerank" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// Deliberately unsorted, with a duplicate and an out-of-range index.
		_, _ = w.Write([]byte(`{"results":[
			{"index":2,"relevance_score":0.9},
			{"index":0,"relevance_score":0.5},
			{"index":99,"relevance_score":1.0},
			{"index":2,"relevance_score":0.8}
		]}`))
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL+"/v1")

	hits := []fusedHit{
		{Filepath: "a.md", Body: strings.Repeat("x", 5000)},
		{Filepath: "b.md", Body: "bbb"},
		{Filepath: "c.md", Body: "ccc"},
		{Filepath: "d.md", Body: "ddd"},
	}
	out, err := rerankHits("rerank-model", "the query", hits, 3)
	if err != nil {
		t.Fatalf("rerankHits: %v", err)
	}
	if gotReq.Model != "rerank-model" || gotReq.Query != "the query" {
		t.Errorf("payload = %+v", gotReq)
	}
	if len(gotReq.Documents) != 3 || len(gotReq.Documents[0]) != 4000 ||
		gotReq.Documents[1] != "bbb" || gotReq.Documents[2] != "ccc" {
		t.Errorf("documents sent to reranker = %d docs, first len %d", len(gotReq.Documents), len(gotReq.Documents[0]))
	}
	want := []string{"c.md", "a.md", "b.md", "d.md"}
	if len(out) != len(want) {
		t.Fatalf("got %d hits, want %d: %+v", len(out), len(want), out)
	}
	for i, h := range out {
		if h.Filepath != want[i] {
			t.Errorf("hit %d = %q, want %q", i, h.Filepath, want[i])
		}
	}
}

func TestRerankHitsReturnsErrorOnBackendFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "reranker down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)

	hits := []fusedHit{{Filepath: "a.md", Body: "a"}, {Filepath: "b.md", Body: "b"}}
	if _, err := rerankHits("m", "q", hits, 2); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("rerankHits error = %v, want HTTP 503", err)
	}
}

func TestRunHybridReranksAndFallsBack(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	docs := []struct {
		collection, path string
		vec              []float32
	}{
		{"c", "a.md", []float32{1, 0}},
		{"c", "b.md", []float32{0.8, 0.6}},
	}
	src := vectorIndex(t, dir, "v", docs)

	rerankFails := false
	rerankCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/embeddings":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"embedding":[1,0]}]}`))
		case "/rerank":
			rerankCalls++
			if rerankFails {
				http.Error(w, "reranker down", http.StatusServiceUnavailable)
				return
			}
			var req struct {
				Model     string   `json:"model"`
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.Model != "rerank-model" || len(req.Documents) != 2 {
				http.Error(w, "bad rerank request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)
	t.Setenv("QMD_RERANK_MODEL", "rerank-model")
	t.Setenv("QMD_RERANK_TOPN", "20")

	hits, err := runHybrid([]indexSource{src}, "query", 5, "", 0)
	if err != nil {
		t.Fatalf("runHybrid: %v", err)
	}
	if len(hits) != 2 || hits[0].Filepath != "qmd://c/b.md" || hits[1].Filepath != "qmd://c/a.md" {
		t.Fatalf("reranked order = %+v, want qmd://c/b.md then qmd://c/a.md", hits)
	}
	if rerankCalls != 1 {
		t.Errorf("rerank calls = %d, want 1", rerankCalls)
	}

	rerankFails = true
	hits, err = runHybrid([]indexSource{src}, "query", 5, "", 0)
	if err != nil {
		t.Fatalf("runHybrid with dead reranker: %v", err)
	}
	if len(hits) != 2 || hits[0].Filepath != "qmd://c/a.md" || hits[1].Filepath != "qmd://c/b.md" {
		t.Fatalf("fallback order = %+v, want original qmd://c/a.md then qmd://c/b.md", hits)
	}
	if rerankCalls != 2 {
		t.Errorf("rerank calls = %d, want 2", rerankCalls)
	}
}

func TestNamedSourcesDefaultsAndOrders(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	makeIndex := func(name string) {
		db := filepath.Join(dir, name+".sqlite")
		yml := "db_path: " + db + "\ncollections: {}\n"
		if err := os.WriteFile(filepath.Join(dir, name+".yml"), []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := store.NewStore(db)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"index", "beta", "alpha"} {
		makeIndex(name)
	}

	defaults, err := namedSources(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(defaults) != 1 || defaults[0].Name != "index" {
		t.Fatalf("namedSources(nil) = %v, want default index only", defaults)
	}
	closeSources(defaults)

	ordered, err := namedSources([]string{"beta", "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ordered) != 2 || ordered[0].Name != "beta" || ordered[1].Name != "alpha" {
		t.Fatalf("namedSources order = %v, want [beta alpha]", ordered)
	}
	closeSources(ordered)

	if _, err := namedSources([]string{"missing"}); err == nil {
		t.Fatal("missing named index reported success")
	}
}

func TestIndexPrefixNarrowsKnownIndex(t *testing.T) {
	sources := []indexSource{{Name: "alpha"}, {Name: "beta"}}
	got, rest := indexPrefix(sources, "beta:qmd://beta/report.md")
	if len(got) != 1 || got[0].Name != "beta" || rest != "qmd://beta/report.md" {
		t.Fatalf("indexPrefix = %v %q, want [beta] qmd://beta/report.md", got, rest)
	}
	for _, input := range []string{"qmd://beta/report.md", ":qmd://beta/report.md", "unknown:qmd://beta/report.md"} {
		got, rest := indexPrefix(sources, input)
		if len(got) != len(sources) || rest != input {
			t.Errorf("indexPrefix(%q) = %v %q, want unchanged", input, got, rest)
		}
	}
}
