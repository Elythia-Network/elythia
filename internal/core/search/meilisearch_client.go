package search

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"

	meili "github.com/meilisearch/meilisearch-go"
)

// meilisearchTimeout bounds one attempt of a call to Meilisearch, including
// reading the response.
//
// ここから呼ぶのは、検索、文書 1 件の登録と削除、id を並べた削除、索引の設定だけ。登録・削除・設定は
// Meilisearch がタスクとして受け付けてすぐに返す (処理の完了は待たない) ので、長く
// かかる呼び出しは無い。索引の作り直しのような大きな送信を足すときは、別のクライアント
// を使う。ノートの検索は利用者が待つので、画面が諦める前に返せる長さにする。
const meilisearchTimeout = 10 * time.Second

// newMeilisearchTransport returns a transport with the values of the SDK's own
// default one, which it does not export.
//
// http.DefaultTransport の Clone は使わない。HTTP/2 用の TLS の設定まで写るので、
// SDK の既定 (HTTP/1.1 だけ) と変わる。
func newMeilisearchTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

// MeilisearchClient adapts the upstream meilisearch-go SDK to the
// MeilisearchIndex interface this package consumes.
//
// Construction is split into NewMeilisearchService (one connection per
// process) and OpenIndex (one wrapper per index name) so the same SDK client
// can be reused for multiple Misskey indices in the future (e.g. notes,
// users, hashtags).
type MeilisearchClient struct {
	index meili.IndexManager
}

// NewMeilisearchService dials the Meilisearch host and returns the underlying
// SDK service manager.  Callers must hold on to the returned ServiceManager
// (e.g. on `Server`) so that it survives for the process lifetime.
//
// The SDK's own client has no deadline, so one is set per attempt (#4557).
func NewMeilisearchService(host, apiKey string) meili.ServiceManager {
	return newMeilisearchService(host, apiKey, newMeilisearchTransport())
}

func newMeilisearchService(host, apiKey string, transport http.RoundTripper) meili.ServiceManager {
	opts := []meili.Option{meili.WithCustomClient(&http.Client{Timeout: meilisearchTimeout, Transport: transport})}
	if apiKey != "" {
		opts = append(opts, meili.WithAPIKey(apiKey))
	}
	return meili.New(host, opts...)
}

// OpenIndex returns a MeilisearchIndex wrapper for the given index name on
// the supplied service manager.
func OpenIndex(svc meili.ServiceManager, indexName string) *MeilisearchClient {
	return &MeilisearchClient{index: svc.Index(indexName)}
}

// AddDocuments uploads (and updates) documents in the index.
func (c *MeilisearchClient) AddDocuments(docs []NoteDocument) error {
	if c == nil || c.index == nil {
		return nil
	}
	if len(docs) == 0 {
		return nil
	}
	primaryKey := "id"
	_, err := c.index.AddDocuments(docs, &meili.DocumentOptions{PrimaryKey: &primaryKey})
	return err
}

// DeleteDocument removes a single document by id.
func (c *MeilisearchClient) DeleteDocument(id string) error {
	if c == nil || c.index == nil {
		return nil
	}
	_, err := c.index.DeleteDocument(id, nil)
	return err
}

// DeleteDocuments removes the documents with the given ids in one request. Ids
// the index does not hold are ignored.
func (c *MeilisearchClient) DeleteDocuments(ids []string) error {
	if c == nil || c.index == nil || len(ids) == 0 {
		return nil
	}
	_, err := c.index.DeleteDocuments(ids, nil)
	return err
}

// Search runs a search query and returns the trimmed-down hit list this
// package needs (id + createdAt only).
func (c *MeilisearchClient) Search(query string, req IndexSearchRequest) (*IndexSearchResponse, error) {
	if c == nil || c.index == nil {
		return &IndexSearchResponse{}, nil
	}
	sdkReq := &meili.SearchRequest{
		Limit:                req.Limit,
		Offset:               req.Offset,
		AttributesToRetrieve: req.AttributesToRetrieve,
		Sort:                 req.Sort,
	}
	if req.Filter != "" {
		sdkReq.Filter = req.Filter
	}
	if req.MatchingStrategy != "" {
		sdkReq.MatchingStrategy = meili.MatchingStrategy(req.MatchingStrategy)
	}
	resp, err := c.index.Search(query, sdkReq)
	if err != nil {
		return nil, err
	}
	out := &IndexSearchResponse{Hits: make([]IndexSearchHit, 0, len(resp.Hits))}
	for _, hit := range resp.Hits {
		converted, err := decodeHit(hit)
		if err != nil {
			return nil, err
		}
		out.Hits = append(out.Hits, converted)
	}
	return out, nil
}

// UpdateSettings translates our neutral IndexSettings into the SDK shape and
// pushes them to Meilisearch.
func (c *MeilisearchClient) UpdateSettings(settings IndexSettings) error {
	if c == nil || c.index == nil {
		return nil
	}
	sdkSettings := &meili.Settings{
		SearchableAttributes: settings.SearchableAttributes,
		SortableAttributes:   settings.SortableAttributes,
		FilterableAttributes: settings.FilterableAttributes,
		TypoTolerance:        &meili.TypoTolerance{Enabled: settings.TypoToleranceEnabled},
	}
	if settings.PaginationMaxHits > 0 {
		sdkSettings.Pagination = &meili.Pagination{MaxTotalHits: settings.PaginationMaxHits}
	}
	_, err := c.index.UpdateSettings(sdkSettings)
	return err
}

// decodeHit pulls out the id and (optional) createdAt fields from a generic
// SDK Hit.  Anything else in the document is ignored.
func decodeHit(h meili.Hit) (IndexSearchHit, error) {
	out := IndexSearchHit{}
	if raw, ok := h["id"]; ok {
		var id string
		if err := json.Unmarshal(raw, &id); err != nil {
			return out, fmt.Errorf("failed to decode hit id: %w", err)
		}
		out.ID = id
	}
	if raw, ok := h["createdAt"]; ok {
		var createdAt int64
		if err := json.Unmarshal(raw, &createdAt); err == nil {
			out.CreatedAt = createdAt
		}
	}
	return out, nil
}
