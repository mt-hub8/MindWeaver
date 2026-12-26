package sqlite

import "testing"

func TestSearchReturnsCurrentDocumentTitleWithinOriginalScope(t *testing.T) {
	store := newTestStore(t, newFakeClock(testTime))
	seedRevisionSearchData(t, t.Context(), store)
	for _, title := range []string{"真实资料标题：《部署说明》", "更新后的资料标题"} {
		if _, err := store.db.ExecContext(t.Context(), `UPDATE documents SET title = ? WHERE id = 'doc-active'`, title); err != nil {
			t.Fatal(err)
		}
		for _, scope := range []string{"", "collection-filled", "collection-empty", "collection-missing"} {
			var hits []ChunkHit
			var err error
			if scope == "" {
				hits, err = store.Search(t.Context(), "observability", 10)
			} else {
				hits, err = store.SearchCollection(t.Context(), scope, "observability", 10)
			}
			if err != nil {
				t.Fatalf("search scope %q: %v", scope, err)
			}
			if scope == "collection-empty" || scope == "collection-missing" {
				if len(hits) != 0 {
					t.Fatalf("title join widened scope %q: %#v", scope, hits)
				}
				continue
			}
			if len(hits) != 1 || hits[0].ChunkID != "chunk-old" || hits[0].DocumentID != "doc-active" || hits[0].DocumentTitle != title {
				t.Fatalf("scope %q did not return current persisted title: %#v", scope, hits)
			}
		}
	}
}
