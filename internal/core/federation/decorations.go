package federation

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"math"
	"net/url"
	"reflect"
	"strings"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/misc/remoteurl"
	"github.com/elythia-network/elythia/internal/model"
)

// Limits of the `_cheripia_decorations` import (#4262), the same as cheripia's.
const (
	// decorationItemLimit is how many collection items are read. It matches
	// the i/update limit of worn decorations.
	decorationItemLimit = 16
	// decorationCollectionURIMaxLen bounds the collection URI cheripia keeps
	// in a varchar(512) column. Elythia does not store it, but a longer value
	// is rejected the same way so both sides read the same actors.
	decorationCollectionURIMaxLen = 512
	// decorationImageURLMaxLen bounds an item's image URL.
	decorationImageURLMaxLen = 1024
)

// remoteDecorationIDPrefix starts the id of a decoration imported from a
// remote actor. The catalog uses aidx ids (lowercase alphanumerics), so an id
// with a colon never matches a catalog row (#4262).
const remoteDecorationIDPrefix = "remote:"

// decorationSupportedProperties are the property names a Decoration item may
// list in required_properties for Elythia to use it. flipV is not among
// them: Elythia cannot draw a vertical flip.
var decorationSupportedProperties = map[string]bool{
	"image": true, "angle": true, "flipH": true, "offsetX": true, "offsetY": true, "scale": true, "opacity": true,
}

// updateDecorations imports a remote actor's avatar decorations from its
// `_cheripia_decorations` collection into user.avatarDecorations (#4262).
//
// cheripia (cheripia-dev/cheripia#35) の remoteDecorationsFromAp と同じ規則で読む。
//
//   - `_cheripia_decorations` が無い actor は装飾なしにする。cheripia は旧来の
//     REST の方式に戻るが、Elythia はその経路を持たない (#3001 で取り下げた)
//   - コレクションの id があれば、actor と同じ origin であること。orderedItems が
//     無く first を辿ったときは、ページの partOf がコレクションの URI と一致すること
//   - actor に埋め込まれたコレクションは、orderedItems か first があるときだけ
//     中身を読む。参照だけのオブジェクトは id を URI として取りに行く (cheripia は
//     常に id から取る)
//   - 項目は先頭 16 件まで。URI だけの項目は取りに行き、1 件でも取れなければ
//     **更新全体を見送って今の装飾を残す**。取れた分だけで上書きすると、相手が
//     一時的に落ちているだけで装飾が消える
//   - コレクション自体を取れないときも、今の装飾を残す
//
// **best-effort。** ここでの失敗が actor の取得を巻き戻すことは無い (featured と同じ)。
// 画像は保存せず、`avatar_decoration` に行も作らない。画像の URL を要素に持たせ、
// packer がメディアプロキシで包む。
func (r *Resolver) updateDecorations(user *model.User, actor *activitypub.Person) {
	if r.userRepo == nil || user == nil || user.Host == nil || user.URI == nil || *user.URI == "" || user.IsDeleted {
		return
	}
	decorations, ok := r.fetchRemoteDecorations(*user.URI, actor.DecorationsRaw)
	if !ok {
		return
	}
	raw, err := json.Marshal(decorations)
	if err != nil {
		return
	}
	// 変わらなければ書かない。作ったばかりの行は空 (列の既定 '[]' は DB 側) なので、
	// 空と [] を同じに扱う。そうしないと、装飾の無い actor を取り込むたびに書く。
	if sameDecorations(user.AvatarDecorations, raw) {
		return
	}
	if err := r.userRepo.UpdateUser(user.ID, map[string]any{
		// jsonb の列には文字列で渡す (core/user.UpdateProfile と同じ)。
		"avatarDecorations": string(raw),
	}); err != nil {
		slog.Warn("federation: failed to store avatar decorations", "userId", user.ID, "err", err)
		return
	}
	user.AvatarDecorations = raw
}

// fetchRemoteDecorations reads the collection the actor advertised and turns
// its items into stored entries. ok=false means "keep the current
// decorations" (a fetch or a check failed); an empty slice means "none".
func (r *Resolver) fetchRemoteDecorations(actorURI string, advertised json.RawMessage) ([]map[string]any, bool) {
	advertised = bytes.TrimSpace(advertised)
	if len(advertised) == 0 || bytes.Equal(advertised, []byte("null")) {
		return []map[string]any{}, true
	}
	actorURL, err := url.Parse(actorURI)
	if err != nil {
		return nil, false
	}

	var collectionURI string
	var collection decorationCollection
	inline := advertised[0] == '{'
	if inline {
		if json.Unmarshal(advertised, &collection) != nil {
			// 守りの枝。advertised は actor から取り出した正しい JSON で、
			// decorationCollection の各項目は寛容に読むので、今は通らない。
			// 読めない形が来るようになっても、今の装飾を消さない。
			return nil, false
		}
		collectionURI = rawID(collection.ID)
		// 中身 (orderedItems / first) を持たない参照だけのオブジェクトは、id を
		// URI として取りに行く。cheripia は埋め込みの中身を読まず、常に id から
		// 取るので、ここで空として読むと、相手の装飾を黙って消してしまう。
		if collection.OrderedItems == nil && isNullOrEmpty(collection.First) {
			inline = false
			collection = decorationCollection{}
		}
	}
	if !inline {
		s := collectionURI
		if advertised[0] != '{' && json.Unmarshal(advertised, &s) != nil {
			s = ""
		}
		if !validDecorationCollectionURI(s) {
			// 保存できない形の値は「申告なし」と同じに扱う (cheripia の getDecorationsUri)。
			return []map[string]any{}, true
		}
		collectionURI = s
		// actor と別のホストのコレクションは読まない。読んだ後の id の origin の
		// 確かめ (cheripia と同じ) は、取りに行った先がその id を名乗れば通って
		// しまうので、取りに行く前にも縛る (featured と同じ)。
		if err := assertRequestHostMatches(actorURI, s); err != nil {
			slog.Warn("federation: avatar decoration collection host mismatch", "actor", actorURI, "uri", s, "err", err)
			return nil, false
		}
		if !r.hostAllowedForURI(s) {
			return nil, false
		}
		body, err := r.fetcher.FetchObject(s)
		if err != nil {
			slog.Warn("federation: failed to fetch avatar decorations", "uri", s, "err", err)
			return nil, false
		}
		if json.Unmarshal(body, &collection) != nil {
			return nil, false
		}
	}

	// OrderedCollection であること。エラーの応答のような別の JSON を空の
	// コレクションと取り違えて装飾を消さない (cheripia の resolveOrderedCollection と同じ)。
	if collection.Type.String() != "OrderedCollection" {
		slog.Warn("federation: avatar decorations is not an OrderedCollection", "actor", actorURI, "type", collection.Type.String())
		return nil, false
	}
	// id があれば actor と同じ origin であること。読めない id は不一致と同じに扱う。
	if len(bytes.TrimSpace(collection.ID)) > 0 && string(bytes.TrimSpace(collection.ID)) != "null" {
		id := rawID(collection.ID)
		u, err := url.Parse(id)
		if id == "" || err != nil || u.Scheme == "" || u.Host == "" || !sameOrigin(u, actorURL) {
			slog.Warn("federation: avatar decoration collection origin mismatch", "actor", actorURI, "id", id)
			return nil, false
		}
	}

	items := collection.OrderedItems
	if items == nil && !isNullOrEmpty(collection.First) {
		page, ok := r.decorationPage(actorURI, collection.First)
		if !ok {
			return nil, false
		}
		if partOf := rawID(page.PartOf); partOf == "" || partOf != collectionURI {
			slog.Warn("federation: avatar decoration page partOf mismatch", "actor", actorURI, "partOf", partOf)
			return nil, false
		}
		items = page.OrderedItems
		if items == nil {
			items = page.Items
		}
	}
	if len(items) > decorationItemLimit {
		items = items[:decorationItemLimit]
	}

	resolved, ok := r.resolveDecorationItems(actorURI, items)
	if !ok {
		return nil, false
	}
	out := make([]map[string]any, 0, len(resolved))
	for _, item := range resolved {
		if entry, ok := decorationEntry(item); ok {
			out = append(out, entry)
		}
	}
	return out, true
}

// decorationCollection is the part of an OrderedCollection (or page) the
// import reads. APRawList takes a single object as one item.
type decorationCollection struct {
	Type         activitypub.APType    `json:"type"`
	ID           json.RawMessage       `json:"id"`
	First        json.RawMessage       `json:"first"`
	PartOf       json.RawMessage       `json:"partOf"`
	OrderedItems activitypub.APRawList `json:"orderedItems"`
	Items        activitypub.APRawList `json:"items"`
}

// decorationPage returns the first page, fetching it when only its URI is
// given.
func (r *Resolver) decorationPage(actorURI string, first json.RawMessage) (decorationCollection, bool) {
	var page decorationCollection
	first = bytes.TrimSpace(first)
	if first[0] == '{' {
		return page, json.Unmarshal(first, &page) == nil
	}
	var uri string
	if json.Unmarshal(first, &uri) != nil || uri == "" || assertRequestHostMatches(actorURI, uri) != nil || !r.hostAllowedForURI(uri) {
		return page, false
	}
	body, err := r.fetcher.FetchObject(uri)
	if err != nil {
		slog.Warn("federation: failed to fetch avatar decoration page", "uri", uri, "err", err)
		return page, false
	}
	return page, json.Unmarshal(body, &page) == nil
}

// resolveDecorationItems fetches the items given only by URI. Inline items are
// passed through; a URI that cannot be fetched fails the whole import.
func (r *Resolver) resolveDecorationItems(actorURI string, items []json.RawMessage) ([]json.RawMessage, bool) {
	out := make([]json.RawMessage, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		item = bytes.TrimSpace(item)
		if len(item) == 0 {
			continue
		}
		if item[0] != '"' {
			// インラインの要素は、null のような不正な値も含めてそのまま渡し、
			// decorationEntry で飛ばす。失敗には数えない。数えると、相手が直す
			// まで更新が止まり続ける (cheripia と同じ)。
			out = append(out, item)
			continue
		}
		var uri string
		if json.Unmarshal(item, &uri) != nil {
			continue
		}
		// 同じ URI は 1 回だけ使う。同じ装飾を二重に着けない。
		if seen[uri] {
			continue
		}
		seen[uri] = true
		// 項目も actor と同じホストに限る。cheripia は項目を全部インラインで送るので
		// 読めなくなるものは無く、別のホストへの取得を相手に起こさせない。
		if uri == "" || assertRequestHostMatches(actorURI, uri) != nil || !r.hostAllowedForURI(uri) {
			return nil, false
		}
		body, err := r.fetcher.FetchObject(uri)
		if err != nil {
			slog.Warn("federation: failed to fetch avatar decoration", "uri", uri, "err", err)
			return nil, false
		}
		out = append(out, body)
	}
	return out, true
}

// decorationItem is the part of a Decoration item the import reads.
type decorationItem struct {
	Type               activitypub.APType `json:"type"`
	Image              json.RawMessage    `json:"image"`
	RequiredProperties json.RawMessage    `json:"required_properties"`
	Angle              any                `json:"angle"`
	FlipH              any                `json:"flipH"`
	OffsetX            any                `json:"offsetX"`
	OffsetY            any                `json:"offsetY"`
	Scale              any                `json:"scale"`
	Opacity            any                `json:"opacity"`
}

// decorationEntry turns one Decoration item into a stored entry, converting
// cheripia's units (radians, the avatar side) back into the stored ones (a
// turn, the image size) and clamping them into the ranges i/update accepts.
func decorationEntry(raw json.RawMessage) (map[string]any, bool) {
	var item decorationItem
	if json.Unmarshal(raw, &item) != nil || item.Type.String() != "Decoration" {
		return nil, false
	}
	// 必須と宣言された性質に、対応していないもの (flipV を含む) があれば飛ばす。
	// 配列でない値は 1 要素として読む (cheripia の toArray と同じ。JSON-LD の compact は
	// 1 要素の配列を値 1 つに潰す)。文字列でない要素も、対応していない宣言と同じに扱う。
	if !decorationRequirementsSupported(item.RequiredProperties) {
		return nil, false
	}
	imageURL, ok := decorationImageURL(item.Image)
	if !ok {
		return nil, false
	}
	turns := finiteNumber(item.Angle, 0) / (2 * math.Pi)
	entry := map[string]any{
		"id":        remoteDecorationIDPrefix + shortHash(imageURL),
		"remoteUrl": imageURL,
		// 1 周で正規化して、i/update の範囲 [-0.5, 0.5] に入れる。
		"angle":   turns - math.Round(turns),
		"flipH":   item.FlipH == true,
		"offsetX": clamp(finiteNumber(item.OffsetX, 0)/2, -0.25, 0.25),
		"offsetY": clamp(finiteNumber(item.OffsetY, 0)/2, -0.25, 0.25),
	}
	// 既定 (1) は i/update と同じく保存しない。下限は Elythia の範囲 (0.1) で、
	// cheripia (0.5) より緩い。
	if scale := clamp(finiteNumber(item.Scale, 2)/2, 0.1, 1.5); scale != 1 {
		entry["scale"] = scale
	}
	if opacity := clamp(finiteNumber(item.Opacity, 1), 0.1, 1); opacity != 1 {
		entry["opacity"] = opacity
	}
	return entry, true
}

// decorationRequirementsSupported reports whether Elythia understands every
// property an item lists in required_properties. A missing or null value
// lists nothing; a single value counts as a one-element list.
func decorationRequirementsSupported(raw json.RawMessage) bool {
	var v any
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &v) != nil {
		return true
	}
	list, ok := v.([]any)
	if !ok {
		if v == nil {
			return true
		}
		list = []any{v}
	}
	for _, p := range list {
		name, _ := p.(string)
		if !decorationSupportedProperties[name] {
			return false
		}
	}
	return true
}

// decorationImageURL reads the image URL of an item, which cheripia sends as
// an Image object and may send as a bare URL.
func decorationImageURL(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if raw[0] == '"' {
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
	} else {
		var img struct {
			URL any `json:"url"`
		}
		if json.Unmarshal(raw, &img) != nil {
			return "", false
		}
		s, _ = img.URL.(string)
	}
	return validDecorationImageURL(s)
}

// sameDecorations reports whether the stored jsonb already holds next. The
// database returns jsonb in its own spacing and key order, so the values are
// compared decoded. An empty column counts as [].
func sameDecorations(stored, next []byte) bool {
	var a, b any
	stored = bytes.TrimSpace(stored)
	if len(stored) == 0 {
		stored = []byte("[]")
	}
	if json.Unmarshal(stored, &a) != nil || json.Unmarshal(next, &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// validDecorationImageURL applies cheripia's isValidRemoteDecorationUrl
// (https, a host, no userinfo, no NUL, at most 1024 characters) and then the
// shape the media proxy can wrap.
//
// userinfo 付きの URL は、プロキシの URL を作るときに認証情報を相手に渡しうるので
// 拒否する (cheripia と同じ)。
func validDecorationImageURL(s string) (string, bool) {
	if s == "" || len(s) > decorationImageURLMaxLen || strings.ContainsRune(s, 0) {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	clean, ok := remoteurl.Media(s)
	if !ok || len(clean) > decorationImageURLMaxLen {
		return "", false
	}
	return clean, true
}

// validDecorationCollectionURI reports whether an advertised collection URI
// is an absolute http(s) URL of at most 512 characters, as cheripia accepts.
func validDecorationCollectionURI(s string) bool {
	if s == "" || len(s) > decorationCollectionURIMaxLen {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

// rawID returns the id of a JSON value that is an IRI string or an object
// with a string id, or "" for anything else.
func rawID(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var s string
	if raw[0] == '"' {
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	var obj struct {
		ID any `json:"id"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		s, _ = obj.ID.(string)
	}
	return s
}

// isNullOrEmpty reports whether a raw JSON value is missing or null.
func isNullOrEmpty(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func finiteNumber(v any, def float64) float64 {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return def
	}
	return f
}

func clamp(v, lo, hi float64) float64 {
	return math.Max(lo, math.Min(hi, v))
}

// shortHash names a remote decoration by its image URL, so the same image
// keeps the same id across refreshes.
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
