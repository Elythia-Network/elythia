package avatardecoration

import (
	"encoding/json"
	"math"

	"github.com/elythia-network/elythia/internal/repository"
)

// StoredEntry is one element of `user.avatarDecorations` as i/update and the
// federation importer store it. Missing placement values take their defaults
// (0 / false / 1).
type StoredEntry struct {
	ID        string
	EmojiName string
	// RemoteURL is set only on an entry imported from a remote actor's
	// `_cheripia_decorations` (#4262). It is the image URL the remote server
	// sent; the packer serves it through the media proxy.
	RemoteURL string
	Angle     float64
	FlipH     bool
	OffsetX   float64
	OffsetY   float64
	Scale     float64
	Opacity   float64
}

// ParseStored reads the raw `user.avatarDecorations` jsonb. Entries without
// an id are skipped; unreadable input yields no entries.
func ParseStored(raw []byte) []StoredEntry {
	var rows []map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &rows) != nil {
		return nil
	}
	out := make([]StoredEntry, 0, len(rows))
	for _, r := range rows {
		id, _ := r["id"].(string)
		if id == "" {
			continue
		}
		e := StoredEntry{ID: id, Scale: 1, Opacity: 1}
		e.EmojiName, _ = r["emojiName"].(string)
		e.RemoteURL, _ = r["remoteUrl"].(string)
		e.Angle = finite(r["angle"], 0)
		e.FlipH, _ = r["flipH"].(bool)
		e.OffsetX = finite(r["offsetX"], 0)
		e.OffsetY = finite(r["offsetY"], 0)
		e.Scale = finite(r["scale"], 1)
		e.Opacity = finite(r["opacity"], 1)
		out = append(out, e)
	}
	return out
}

func finite(v any, def float64) float64 {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return def
	}
	return f
}

// FederatedImage is the image half of one decoration sent over ActivityPub:
// the image URL with the name and description the receiver may show.
type FederatedImage struct {
	URL     string
	Name    string
	Summary string
}

// FederatedEntry pairs a worn decoration with its resolved image.
type FederatedEntry struct {
	StoredEntry
	Image FederatedImage
}

// EmojiLookup resolves an emoji-backed decoration (#2975) to its current URL
// and name, leaving out what may not be federated. It is satisfied by
// *EmojiResolver.
type EmojiLookup interface {
	LookupFederatedEmojiDecoration(emojiID string) (url string, name string, ok bool)
}

// FederationSource resolves a local user's worn decorations into what the
// `_cheripia_decorations` collection sends (#4262).
type FederationSource struct {
	catalog repository.AvatarDecorationRepository
	emoji   EmojiLookup
}

// NewFederationSource builds a FederationSource. Either argument may be nil;
// entries it would resolve are then left out.
func NewFederationSource(catalog repository.AvatarDecorationRepository, emoji EmojiLookup) *FederationSource {
	return &FederationSource{catalog: catalog, emoji: emoji}
}

// Resolve returns the worn decorations of raw that can be sent, in order.
//
// **packer が出さないものは送らない。** カタログから消えた装飾、削除された・
// センシティブにされた・リモートの絵文字が当たる。加えて、ローカル限定の絵文字
// (#1868) は表示はするが連合には出さない (ノートの tag からも除いている)。絵文字の判断は packer と同じ
// EmojiLookup に任せ、ローカルの表示と連合で食い違わないようにする。リモートから
// 取り込んだ要素 (RemoteURL あり) はローカルの利用者には付かないが、付いていても
// 送り返さない。
//
// 絵文字は名前を送らず、画像の URL と今の名前だけを、カタログの装飾と同じ形で
// 送る。受け手に同じ絵文字が無くても描けるようにするため。
func (s *FederationSource) Resolve(raw []byte) ([]FederatedEntry, error) {
	entries := ParseStored(raw)
	if len(entries) == 0 {
		return nil, nil
	}
	var catalog map[string]FederatedImage
	out := make([]FederatedEntry, 0, len(entries))
	for _, e := range entries {
		switch {
		case e.RemoteURL != "":
			continue
		case e.EmojiName != "":
			if s.emoji == nil {
				continue
			}
			url, name, ok := s.emoji.LookupFederatedEmojiDecoration(e.ID)
			if !ok {
				continue
			}
			out = append(out, FederatedEntry{StoredEntry: e, Image: FederatedImage{URL: url, Name: name}})
		default:
			if s.catalog == nil {
				continue
			}
			if catalog == nil {
				// カタログは管理者が登録するもので数が少ないので、1 回で全部読む。
				rows, err := s.catalog.List()
				if err != nil {
					return nil, err
				}
				catalog = make(map[string]FederatedImage, len(rows))
				for _, d := range rows {
					catalog[d.ID] = FederatedImage{URL: d.URL, Name: d.Name, Summary: d.Description}
				}
			}
			img, ok := catalog[e.ID]
			if !ok {
				continue
			}
			out = append(out, FederatedEntry{StoredEntry: e, Image: img})
		}
	}
	return out, nil
}
