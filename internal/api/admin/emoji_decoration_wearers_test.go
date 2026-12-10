package admin_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// stubWearers maps an emoji id to the local users wearing it.
type stubWearers struct {
	wearers map[string][]string
	asked   [][]string
}

func (s *stubWearers) LocalUserIDsWearing(ids []string) ([]string, error) {
	s.asked = append(s.asked, ids)
	var out []string
	for _, id := range ids {
		out = append(out, s.wearers[id]...)
	}
	return out, nil
}

// Deleting an emoji or marking it sensitive takes it off the federated
// decoration collection, so the wearers' followers get Update(Person) to
// fetch it again (#4262). Renaming it or other edits do not.
func TestEmojiDecorationWearers_GetUpdatePerson(t *testing.T) {
	seed := func() []*model.Emoji {
		return []*model.Emoji{{ID: "e1", Name: "blob"}, {ID: "e2", Name: "cat"}, {ID: "e3", Name: "dog"}}
	}
	wearers := map[string][]string{"e1": {"alice"}, "e2": {"bob", "carol"}, "e3": {"dave"}}
	t.Run("delete", func(t *testing.T) {
		h, _ := setupEmojiHandler(t, seed()...)
		hook := &recordingUserCalls{}
		h.SetProfileUpdateHook(hook)
		h.SetDecorationWearerFinder(&stubWearers{wearers: wearers})

		rec := doPost(h.EmojiDelete, `{"id":"e1"}`, adminUser)
		require.Equal(t, http.StatusNoContent, rec.Code)
		assert.Equal(t, []string{"alice"}, hook.calls)
	})
	t.Run("delete-bulk", func(t *testing.T) {
		h, _ := setupEmojiHandler(t, seed()...)
		hook := &recordingUserCalls{}
		h.SetProfileUpdateHook(hook)
		h.SetDecorationWearerFinder(&stubWearers{wearers: wearers})

		rec := doPost(h.EmojiDeleteBulk, `{"ids":["e2","e3"]}`, adminUser)
		require.Equal(t, http.StatusNoContent, rec.Code)
		assert.Equal(t, []string{"bob", "carol", "dave"}, hook.calls)
	})
	t.Run("marked sensitive", func(t *testing.T) {
		h, _ := setupEmojiHandler(t, seed()...)
		hook := &recordingUserCalls{}
		h.SetProfileUpdateHook(hook)
		h.SetDecorationWearerFinder(&stubWearers{wearers: wearers})

		rec := doPost(h.EmojiUpdate, `{"id":"e1","isSensitive":true}`, adminUser)
		require.Equal(t, http.StatusNoContent, rec.Code)
		assert.Equal(t, []string{"alice"}, hook.calls)
	})
	t.Run("made local-only", func(t *testing.T) {
		h, _ := setupEmojiHandler(t, seed()...)
		hook := &recordingUserCalls{}
		h.SetProfileUpdateHook(hook)
		h.SetDecorationWearerFinder(&stubWearers{wearers: wearers})

		rec := doPost(h.EmojiUpdate, `{"id":"e2","localOnly":true}`, adminUser)
		require.Equal(t, http.StatusNoContent, rec.Code)
		assert.Equal(t, []string{"bob", "carol"}, hook.calls)
	})
	t.Run("renamed or edited", func(t *testing.T) {
		h, _ := setupEmojiHandler(t, append(seed(), &model.Emoji{ID: "e4", Name: "shy", IsSensitive: true})...)
		hook := &recordingUserCalls{}
		h.SetProfileUpdateHook(hook)
		finder := &stubWearers{wearers: map[string][]string{"e1": {"alice"}, "e4": {"erin"}}}
		h.SetDecorationWearerFinder(finder)

		for _, body := range []string{
			`{"id":"e1","name":"blob2"}`,
			`{"id":"e1","category":"faces"}`,
			`{"id":"e1","isSensitive":false}`,
			// 既にセンシティブな絵文字を編集しても、もう一度は出さない。
			`{"id":"e4","category":"faces"}`,
		} {
			rec := doPost(h.EmojiUpdate, body, adminUser)
			require.Equal(t, http.StatusNoContent, rec.Code, body)
		}
		assert.Empty(t, hook.calls)
		assert.Empty(t, finder.asked, "no lookup when nothing is taken off")
	})
}
