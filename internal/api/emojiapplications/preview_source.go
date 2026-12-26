package emojiapplications

import (
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// previewSource reads the rows the previews come from. Each function returns
// repository.ErrNotFound for a missing row and any other error when the row
// could not be read. A nil function means the lookup is not wired.
type previewSource struct {
	file       func(id string) (*model.DriveFile, error)
	emojiByID  func(id string) (*model.Emoji, error)
	emojiByKey func(name string, host *string) (*model.Emoji, error)
}

// directSource reads one row per call.
func (h *Handler) directSource() previewSource {
	var src previewSource
	if h.files != nil {
		src.file = h.files.FindByID
	}
	if h.emojis != nil {
		src.emojiByID = h.emojis.FindByID
		src.emojiByKey = h.emojis.FindByNameAndHost
	}
	return src
}

// batchSource reads the rows apps need up front, with one query per kind.
func (h *Handler) batchSource(apps []model.EmojiApplication) previewSource {
	var fileIDs, emojiIDs []string
	var keys []model.EmojiKey
	for i := range apps {
		app := &apps[i]
		switch previewSourceFor(app) {
		case PreviewSourceApprovedEmoji:
			if app.EmojiID != nil && *app.EmojiID != "" {
				emojiIDs = append(emojiIDs, *app.EmojiID)
			}
		case PreviewSourceRemoteEmoji:
			// EmojiKey では空の host がローカルを指す。リモートの絵文字ではないので、
			// 引かずに「無い」とする。
			if *app.RemoteHost != "" {
				keys = append(keys, model.EmojiKey{Name: *app.RemoteName, Host: *app.RemoteHost})
			}
		default:
			if app.FileID != nil && *app.FileID != "" {
				fileIDs = append(fileIDs, *app.FileID)
			}
		}
	}

	src := h.directSource()
	if h.files != nil {
		src.file = readAll(fileIDs, h.files.FindByIDs, func(f *model.DriveFile) string { return f.ID })
	}
	if h.emojis != nil {
		src.emojiByID = readAll(emojiIDs, h.emojis.FindManyByIDs, func(e *model.Emoji) string { return e.ID })
		byKey := readAll(keys, h.emojis.FindManyByKeys, func(e *model.Emoji) model.EmojiKey {
			k := model.EmojiKey{Name: e.Name}
			if e.Host != nil {
				k.Host = *e.Host
			}
			return k
		})
		src.emojiByKey = func(name string, host *string) (*model.Emoji, error) {
			return byKey(model.EmojiKey{Name: name, Host: *host})
		}
	}
	return src
}

// readAll reads the rows for keys with one call and returns a lookup into them.
//
// **引けなかったことを「無い」に丸めない。** 読み取りが失敗したときは、返ってきた
// 行以外を error にする (呼び出し側が unknown として出す)。
func readAll[K comparable, T any](keys []K, read func([]K) ([]*T, error), keyOf func(*T) K) func(K) (*T, error) {
	found := map[K]*T{}
	var readErr error
	if len(keys) > 0 {
		var rows []*T
		rows, readErr = read(keys)
		for _, row := range rows {
			found[keyOf(row)] = row
		}
	}
	return func(k K) (*T, error) {
		if row := found[k]; row != nil {
			return row, nil
		}
		if readErr != nil {
			return nil, readErr
		}
		return nil, repository.ErrNotFound
	}
}
