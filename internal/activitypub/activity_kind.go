package activitypub

import "encoding/json"

// Activity kinds that ActivityKind returns when the activity has no usable
// type, for the delivery statistics (#3060).
const (
	// ActivityKindOther is an activity whose type is missing, not a string, or
	// not a plain name.
	ActivityKindOther = "other"
	// ActivityKindUnknown is a delivery whose job carries no kind (queued
	// before #3060). ActivityKind never returns it.
	ActivityKindUnknown = "unknown"
)

// maxActivityTypeLen bounds one type name in a kind.
const maxActivityTypeLen = 32

// ActivityKind returns a short label of the activity in body for the delivery
// statistics (#3060): its type, and for Create / Update / Delete / Undo /
// Accept / Reject with an embedded object, the object's type after a slash
// ("Update/Note", "Undo/Follow", "Accept/QuoteRequest"). It returns ActivityKindOther when the type cannot be read.
//
// 配送先の数だけ読み直さないよう、job を積むときに activity ごとに 1 回だけ
// 呼ぶ。集計のキーになるので、名前は英数字だけ・長さに上限を置き、それ以外は
// other にまとめる (本文はこちらが作るものだが、プラグインの activity も通る)。
func ActivityKind(body []byte) string {
	var a struct {
		Type   json.RawMessage `json:"type"`
		Object json.RawMessage `json:"object"`
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return ActivityKindOther
	}
	t, ok := activityTypeName(a.Type)
	if !ok {
		return ActivityKindOther
	}
	switch t {
	// Accept / Reject は、フォローへの返事と引用の承認 (QuoteRequest) を分けて
	// 見たいので中身の型も出す。
	case "Create", "Update", "Delete", "Undo", "Accept", "Reject":
		// object が URI の文字列のとき (Delete の actor など) は中身の型が無い。
		if len(a.Object) == 0 || a.Object[0] != '{' {
			return t
		}
		var o struct {
			Type json.RawMessage `json:"type"`
		}
		if err := json.Unmarshal(a.Object, &o); err != nil {
			return t
		}
		if ot, ok := activityTypeName(o.Type); ok {
			return t + "/" + ot
		}
	}
	return t
}

// activityTypeName reads a JSON string type made of ASCII letters and digits.
func activityTypeName(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	if s == "" || len(s) > maxActivityTypeLen {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return "", false
		}
	}
	return s, true
}
