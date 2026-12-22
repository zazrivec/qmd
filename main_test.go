package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akhenakh/qmd/internal/config"
	"github.com/akhenakh/qmd/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setup(t *testing.T, cols ...config.Collection) {
	s, err := store.NewStore(filepath.Join(t.TempDir(), "test.sqlite"))
	require.NoError(t, err)
	require.NoError(t, s.EnsureVectorTable(4))
	oldStore, oldConfig := globalStore, globalConfig
	globalStore, globalConfig = s, config.Default()
	globalConfig.Collections = cols
	globalConfig.EmbedDimensions = 4
	t.Cleanup(func() {
		s.DB.Close()
		globalStore, globalConfig = oldStore, oldConfig
	})
}

func write(t *testing.T, path, content string) {
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func count(t *testing.T, col string) int {
	n, err := globalStore.CountDocuments(col)
	require.NoError(t, err)
	return n
}

func TestReindexPrunes(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "keep.md"), "keep")
	write(t, filepath.Join(dir, "gone.md"), "gone")
	write(t, filepath.Join(dir, "node_modules", "x", "README.md"), "dependency")
	col := config.Collection{Name: "notes", Path: dir}
	setup(t, col)

	reindex(col)
	require.Equal(t, 3, count(t, "notes"))

	require.NoError(t, os.Remove(filepath.Join(dir, "gone.md")))
	col.Exclude = []string{"node_modules"}
	reindex(col)
	assert.Equal(t, 1, count(t, "notes"))
	_, err := globalStore.GetDocument("notes", "keep.md")
	assert.NoError(t, err)
}

func TestReindexKeepsDocumentsWhenFolderIsEmptyOrMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "notes")
	write(t, filepath.Join(dir, "a.md"), "a")
	col := config.Collection{Name: "notes", Path: dir}
	setup(t, col)
	reindex(col)

	require.NoError(t, os.Remove(filepath.Join(dir, "a.md")))
	reindex(col)
	assert.Equal(t, 1, count(t, "notes"))

	require.NoError(t, os.Remove(dir))
	reindex(col)
	assert.Equal(t, 1, count(t, "notes"))
}

func TestReindexKeepsDocumentsOfSameNamedFolder(t *testing.T) {
	root := t.TempDir()
	one := config.Collection{Name: "docs", Path: filepath.Join(root, "one", "docs")}
	two := config.Collection{Name: "docs", Path: filepath.Join(root, "two", "docs")}
	write(t, filepath.Join(one.Path, "one.md"), "one")
	write(t, filepath.Join(two.Path, "two.md"), "two")
	setup(t, one, two)

	reindex(one)
	reindex(two)
	reindex(one)
	assert.Equal(t, 2, count(t, "docs"))
}

func TestPartlyFailedDocumentStaysPending(t *testing.T) {
	broken := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if broken && strings.Contains(string(body), "second") {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"embedding": []float32{1, 0, 0, 0}, "index": 0}},
		})
	}))
	defer srv.Close()

	setup(t)
	globalConfig.OllamaURL, globalConfig.APIKey = srv.URL, "test"
	globalConfig.ChunkSize, globalConfig.ChunkOverlap = 60, 0
	text := "# Title\n\n" + strings.Repeat("first ", 9) + "\n\n" + strings.Repeat("second ", 8)
	require.NoError(t, globalStore.IndexDocument("notes", "a.md", text))

	generateEmbeddings()
	stats, err := globalStore.GetStats()
	require.NoError(t, err)
	assert.Zero(t, stats.Embeddings)

	broken = false
	generateEmbeddings()
	pending, err := globalStore.GetPendingEmbeddings()
	require.NoError(t, err)
	assert.Empty(t, pending)
	stats, err = globalStore.GetStats()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, stats.Embeddings, 2)
}
