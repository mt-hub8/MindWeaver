package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

type searchHitView struct {
	ChunkID          string  `json:"chunkId"`
	DocumentID       string  `json:"documentId"`
	DocumentTitle    string  `json:"documentTitle"`
	RevisionID       string  `json:"revisionId"`
	Ordinal          int     `json:"ordinal"`
	Snippet          string  `json:"snippet"`
	SnippetTruncated bool    `json:"snippetTruncated"`
	Rank             float64 `json:"rank"`
}

type searchPage struct {
	Hits       []searchHitView `json:"hits"`
	NextOffset *int            `json:"nextOffset,omitempty"`
}

func (api *API) search(response http.ResponseWriter, request *http.Request) {
	if !noUnexpectedQuery(request, "q", "limit", "offset", "collection_id") {
		api.problem(response, request, transport.CodeInvalidArgument, "查找原文的请求无效。")
		return
	}
	query, ok := oneQuery(request, "q")
	if !ok || !validSearch(query) {
		api.problem(response, request, transport.CodeInvalidArgument, "搜索词必须包含至少 3 个字符，且不超过 1024 字节。")
		return
	}
	limit, err := queryLimit(request, 20)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "每次查找的结果数量无效，请重新查找。")
		return
	}
	offset, err := queryOffset(request)
	if err != nil {
		api.problem(response, request, transport.CodeInvalidArgument, "无法继续加载查找结果，请重新查找。")
		return
	}
	// Fetch one extra ordered hit whenever the bounded 100-result window has
	// room. That probe makes nextOffset exact without adding a count query or
	// changing the store contract. Replaying q/scope/offset over unchanged data
	// yields the same page because the store order has a deterministic tie-break.
	fetchLimit := offset + limit + 1
	if fetchLimit > maxSearchWindow {
		fetchLimit = maxSearchWindow
	}
	collectionID, hasCollection := optionalQuery(request, "collection_id")
	var hits []store.ChunkHit
	if hasCollection {
		if !validIdentifier(collectionID) {
			api.problem(response, request, transport.CodeInvalidArgument, "所选资料集无效，请重新选择。")
			return
		}
		hits, err = api.service.SearchCollection(request.Context(), collectionID, query, fetchLimit)
	} else {
		hits, err = api.service.Search(request.Context(), query, fetchLimit)
	}
	if err != nil {
		api.serviceError(response, request, err)
		return
	}
	if len(hits) > fetchLimit {
		hits = hits[:fetchLimit]
	}
	if offset > len(hits) {
		offset = len(hits)
	}
	available := hits[offset:]
	if len(available) > limit {
		available = available[:limit+1]
	}
	body, err := encodeSearchPage(available, offset, limit)
	if err != nil {
		api.problem(response, request, transport.CodeInternal, "无法安全编码搜索结果。")
		return
	}
	writeEncodedJSON(response, http.StatusOK, body)
}

func encodeSearchPage(hits []store.ChunkHit, offset, limit int) ([]byte, error) {
	pageCount := len(hits)
	if pageCount > limit {
		pageCount = limit
	}
	items := make([]searchHitView, 0, pageCount)
	for _, hit := range hits[:pageCount] {
		snippet, truncated := boundedSnippet(hit.Content)
		item := searchHitView{
			ChunkID: hit.ChunkID, DocumentID: hit.DocumentID, DocumentTitle: hit.DocumentTitle, RevisionID: hit.RevisionID,
			Ordinal: hit.Ordinal, Snippet: snippet, SnippetTruncated: truncated, Rank: hit.Rank,
		}
		trialItems := append(items, item)
		trialOffset := offset + len(trialItems)
		trial, err := json.Marshal(searchPage{Hits: trialItems, NextOffset: &trialOffset})
		if err != nil {
			return nil, err
		}
		if len(trial)+1 > maxSearchJSON {
			break
		}
		items = trialItems
	}
	if len(items) == 0 && pageCount != 0 {
		return nil, errors.New("one bounded search hit exceeds response budget")
	}
	result := searchPage{Hits: items}
	if len(items) < len(hits) {
		next := offset + len(items)
		result.NextOffset = &next
	}
	body, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	if len(body) > maxSearchJSON {
		return nil, errors.New("search response exceeds encoding budget")
	}
	return body, nil
}

func boundedSnippet(content string) (string, bool) {
	normalized := strings.ToValidUTF8(content, "\uFFFD")
	changed := normalized != content
	if len(normalized) <= maxSnippetBytes {
		return normalized, changed
	}
	end := maxSnippetBytes
	for end > 0 && !utf8.ValidString(normalized[:end]) {
		end--
	}
	return normalized[:end], true
}
