package gallery_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/api/gallery"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

// failingGalleryDB returns a connection of its own on which the operations of
// kind op ("query", "update" or "delete") on table fail.
func failingGalleryDB(t *testing.T, op, table string) *gorm.DB {
	t.Helper()
	db := testutil.MustOpenTestDB()
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	fail := func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(errDB4577)
		}
	}
	const name = "test:fail_4577"
	var err error
	switch op {
	case "query":
		err = db.Callback().Query().Before("gorm:query").Register(name, fail)
	case "update":
		err = db.Callback().Update().Before("gorm:update").Register(name, fail)
	case "delete":
		err = db.Callback().Delete().Before("gorm:delete").Register(name, fail)
	default:
		t.Fatalf("unknown op %q", op)
	}
	require.NoError(t, err)
	return db
}

// A database failure must not read as "no such post", "not liked" or "not yet
// liked" (#4577). Missing posts, unstorable ids included, keep the endpoint's
// 400.
func TestGallery_DBFailureIs500(t *testing.T) {
	cleanup()
	defer cleanup()
	seedPost(t, &model.GalleryPost{ID: "gp_db", UpdatedAt: time.Now(), Title: "T", UserID: "gal_u1", FileIDs: []string{}, Tags: []string{}})
	owner, other := &model.User{ID: "gal_u1"}, &model.User{ID: "gal_u2"}

	type call func(h *gallery.Handler, postID string) (int, string)
	show := call(func(h *gallery.Handler, id string) (int, string) {
		rec := doPost(h.PostsShow, `{"postId":"`+id+`"}`, other)
		return rec.Code, rec.Body.String()
	})
	del := call(func(h *gallery.Handler, id string) (int, string) {
		rec := doPost(h.PostsDelete, `{"postId":"`+id+`"}`, owner)
		return rec.Code, rec.Body.String()
	})
	update := call(func(h *gallery.Handler, id string) (int, string) {
		rec := doPost(h.PostsUpdate, `{"postId":"`+id+`","title":"T2"}`, owner)
		return rec.Code, rec.Body.String()
	})
	like := call(func(h *gallery.Handler, id string) (int, string) {
		rec := doPost(h.PostsLike, `{"postId":"`+id+`"}`, other)
		return rec.Code, rec.Body.String()
	})
	unlike := call(func(h *gallery.Handler, id string) (int, string) {
		rec := doPost(h.PostsUnlike, `{"postId":"`+id+`"}`, other)
		return rec.Code, rec.Body.String()
	})

	for _, tt := range []struct {
		name, op, table string
		run             call
	}{
		{"show: post", "query", "gallery_post", show},
		{"delete: post", "query", "gallery_post", del},
		{"update: re-read", "query", "gallery_post", update},
		{"like: post", "query", "gallery_post", like},
		{"like: count", "query", "gallery_like", like},
		{"unlike: post", "query", "gallery_post", unlike},
		{"unlike: delete", "delete", "gallery_like", unlike},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := gallery.NewHandler(failingGalleryDB(t, tt.op, tt.table), testIDGen, nil)
			code, body := tt.run(h, "gp_db")
			assert.Equal(t, http.StatusInternalServerError, code, body)
		})
	}
	var likes int64
	require.NoError(t, testDB.Model(&model.GalleryLike{}).Count(&likes).Error)
	assert.Zero(t, likes, "must not like without knowing the current state")

	for _, tt := range []struct {
		name, notFoundID string
		run              call
	}{
		{"show", "1137bf14-c5b0-4604-85bb-5b5371b1cd45", show},
		{"delete", "ae52f367-4bd7-4ecd-afc6-5672fff427f5", del},
		{"like", "56c06af3-1287-442f-9701-c93f7c4a62ff", like},
		{"unlike", "c32e6dd0-b555-4413-925e-b3757d19ed84", unlike},
	} {
		for _, id := range []string{"gp_missing", `a\u0000b`} {
			t.Run(tt.name+" missing "+id, func(t *testing.T) {
				code, body := tt.run(newHandler(), id)
				assert.Equal(t, http.StatusBadRequest, code)
				assert.Contains(t, body, tt.notFoundID)
			})
		}
	}
}

// The like and unlike are already stored when likedCount is updated, so a
// failed counter update stays a success (#4577).
func TestGallery_LikedCountFailureKeepsSuccess(t *testing.T) {
	cleanup()
	defer cleanup()
	seedPost(t, &model.GalleryPost{ID: "gp_cnt", UpdatedAt: time.Now(), Title: "T", UserID: "gal_u1", FileIDs: []string{}, Tags: []string{}})
	h := gallery.NewHandler(failingGalleryDB(t, "update", "gallery_post"), testIDGen, nil)
	logs := captureSlog(t)
	me := &model.User{ID: "gal_u2"}
	assert.Equal(t, http.StatusNoContent, doPost(h.PostsLike, `{"postId":"gp_cnt"}`, me).Code)
	assert.Contains(t, logs.String(), "failed to update likedCount")
	logs.Reset()
	assert.Equal(t, http.StatusNoContent, doPost(h.PostsUnlike, `{"postId":"gp_cnt"}`, me).Code)
	assert.Contains(t, logs.String(), "failed to update likedCount")
}

// captureSlog redirects the default logger to a buffer for the test.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}
