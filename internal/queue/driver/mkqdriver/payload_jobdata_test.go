package mkqdriver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// jobDataTestPayloads are task payloads of every shape a writer frames.
func jobDataTestPayloads(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{
		"object":     []byte(`{"a":1}`),
		"array":      []byte(`[1,{"b":"c"}]`),
		"spaced":     []byte(`{ "a": 1 }`),
		"not json":   []byte("hello"),
		"broken":     []byte(`{"a":}`),
		"raw html":   []byte(`{"a":"<b>"}`),
		"string":     []byte(`"s"`),
		"nil":        nil,
		"empty":      {},
		"japanese":   []byte(`{"content":"今日は\"晴れ\"\\です"}`),
		"null":       []byte(`null`),
		"deep array": []byte(strings.Repeat("[", driver.MaxFramedJSONDepth+1) + strings.Repeat("]", driver.MaxFramedJSONDepth+1)),
	}
	for name, body := range map[string][]byte{
		"verbatim": []byte(`{"type":"Create","object":{"content":"今日は晴れ"}}`),
		"html":     []byte(`{"type":"Create","object":{"content":"<p>a & b</p>"}}`),
		"text":     []byte(`{ "type": "Create" }`),
		"binary":   []byte("\xff\xfe"),
	} {
		d, err := queue.DeliverPayload{Inbox: "https://remote.example/inbox?a=1&b=<x>", Body: body, KeyID: "k", SignerUserID: "u1"}.MarshalJSON()
		require.NoError(t, err)
		in, err := queue.InboxPayload{Body: body, Method: "POST", Headers: map[string]string{"Signature": `keyId="k&<>"`}}.MarshalJSON()
		require.NoError(t, err)
		out["deliver "+name], out["inbox "+name] = d, in
	}
	return out
}

// **mkq に渡す data は、json.Marshal が書くバイト列と同じであること** (#4274)。
// BullMQ の HASH に載る data の形 (古い版や bull-board が読む形) を変えない。
// 印の無い payload は今までどおり json.Marshal が検査し、失敗すれば同じく失敗する
// (addFramed が以前の形に戻す)。
func TestFramedPayload_MarshalJobDataWritesWhatJSONMarshalWrites(t *testing.T) {
	for name, payload := range jobDataTestPayloads(t) {
		for frameName, frame := range map[string]func(string, []byte) framedPayload{
			"current": newFramedPayload, "compact": compactFramedPayload,
			"trusted": trustedFramedPayload, "legacy": legacyFramedPayload,
		} {
			f := frame("ap:deliver", payload)
			f.Delayed = len(payload)%2 == 0
			if f.trusted && !(json.Valid(payload) && driver.IsVerbatimJSONWithin(payload, driver.MaxFramedJSONDepth)) {
				// 約束を破った印は検査しない (下のテスト)。配送と受信の payload は
				// 約束を守る。
				require.False(t, strings.HasPrefix(name, "deliver ") || strings.HasPrefix(name, "inbox "),
					"%s breaks the promise of WithVerbatimJSONPayload", name)
				continue
			}
			want, wantErr := json.Marshal(f)
			got, err := f.MarshalJobData()
			if wantErr != nil {
				assert.Error(t, err, "%s/%s", name, frameName)
				assert.True(t, driver.IsInvalidRawJSON(err), "%s/%s: addFramed must still recognise %v", name, frameName, err)
				continue
			}
			require.NoError(t, err, "%s/%s", name, frameName)
			assert.Equal(t, string(want), string(got), "%s/%s", name, frameName)
		}
	}
}

// **印のある payload は検査せずに継ぎ足す** (#4274)。配送と受信の payload は
// MarshalCompactJSON が形の上で正しい JSON を書く (FuzzActivityBodyRoundTrip)。
// 印の無い同じ payload は、今までどおり検査して失敗する。
func TestFramedPayload_MarshalJobDataSkipsTheCheckOnlyForMarkedPayloads(t *testing.T) {
	bad := []byte(`{"a":}`)
	got, err := trustedFramedPayload("t", bad).MarshalJobData()
	require.NoError(t, err)
	assert.Equal(t, `{"type":"t","bodyJson":{"a":}}`, string(got))

	_, err = compactFramedPayload("t", bad).MarshalJobData()
	require.Error(t, err)

	var added []string
	require.NoError(t, addFramed(compactFramedPayload("t", bad), "t", bad, func(f framedPayload) error {
		data, err := f.MarshalJobData()
		if err != nil {
			return fmt.Errorf("mkq: marshal payload: %w", err)
		}
		added = append(added, string(data))
		return nil
	}))
	assert.Equal(t, []string{`{"type":"t","body":"eyJhIjp9"}`}, added)
}

// **mkq から受け取る data は、json.Unmarshal と同じに読む** (#4274)。今の形、
// #3614 より前の形、他の書き手の形、bodyJson が最後でない形、途中で切れた data。
// json.Unmarshal が読めない data は、エラーにせずにそのまま持つ (管理画面の一覧の
// 1 ページを、1 件のために落とさない。worker は readErr で失敗にする)。
func TestFramedPayload_UnmarshalJobDataReadsLikeJSONUnmarshal(t *testing.T) {
	var data []string
	for _, payload := range jobDataTestPayloads(t) {
		for _, frame := range []func(string, []byte) framedPayload{newFramedPayload, compactFramedPayload, trustedFramedPayload, legacyFramedPayload} {
			if b, err := json.Marshal(frame("ap:deliver", payload)); err == nil {
				data = append(data, string(b))
			}
		}
	}
	data = append(data,
		`{"type":"ap:deliver","body":"eyJhIjoxfQ=="}`,
		`{"type":"t","body":"eyJhIjoxfQ==","bodyJson":null}`,
		`{"bodyJson":{"a":1},"type":"t"}`,
		`{"type":"t","bodyJson":{"a":1},"bodyJson":{"a":2}}`,
		`{"type":"t","body":"eyJhIjoxfQ==","bodyJson":{"a":2}}`,
		`{"Type":"t","bodyJson":{"a":2}}`,
		`{"name":"foreign","data":{"a":1}}`,
		`{"type":1,"bodyJson":{"a":2}}`,
	)
	// 切る対象は名指しで決める (map の順で変えない)。bodyJson が最後の欄にある
	// 配送の data なので、どこで切っても SplitTrailingField が ok を返さない枝を通る。
	full, err := trustedFramedPayload(queue.TaskTypeDeliver, jobDataTestPayloads(t)["deliver verbatim"]).MarshalJobData()
	require.NoError(t, err)
	require.Contains(t, string(full), `,"bodyJson":{`)
	for i := 1; i < len(full); i++ {
		data = append(data, string(full[:i]))
	}
	for _, d := range data {
		var want, got framedPayload
		wantErr := json.Unmarshal([]byte(d), &want)
		require.NoError(t, got.UnmarshalJobData([]byte(d)), "%q", d)
		if wantErr != nil {
			// 読めない data は、そのまま payload として持ち、読めなかったことを覚える。
			assert.Error(t, got.readErr, "%q", d)
			assert.Empty(t, got.Type, "%q", d)
			assert.Equal(t, d, string(got.payload()), "%q", d)
			continue
		}
		assert.NoError(t, got.readErr, "%q", d)
		assert.Equal(t, want.Type, got.Type, "%q", d)
		assert.Equal(t, string(want.payload()), string(got.payload()), "%q", d)
	}
}

// **bodyJson の中身は検査しない** (#4274)。中身は task の payload で、配送と受信は
// 自分の UnmarshalJSON で読む。json.Unmarshal なら失敗する形で、読み直していない
// ことを確かめる。
func TestFramedPayload_UnmarshalJobDataDoesNotValidateThePayload(t *testing.T) {
	d := []byte(`{"type":"ap:deliver","bodyJson":{"a":}}`)
	var viaJSON framedPayload
	require.Error(t, json.Unmarshal(d, &viaJSON))

	var got framedPayload
	require.NoError(t, got.UnmarshalJobData(d))
	assert.Equal(t, "ap:deliver", got.Type)
	assert.Equal(t, `{"a":}`, string(got.payload()))
}

// 遅延の印は往復で残り、bodyJson を最後の欄に保つ (検査せずに切り出す読み方が
// 使える)。印の無い job の data は今までと同じ。
func TestFramedPayload_DelayedMark(t *testing.T) {
	for name, frame := range map[string]func(string, []byte) framedPayload{
		"compact": compactFramedPayload, "trusted": trustedFramedPayload, "legacy": legacyFramedPayload,
	} {
		f := frame("t", []byte(`{"a":1}`))
		plain, err := f.MarshalJobData()
		require.NoError(t, err, name)
		assert.NotContains(t, string(plain), "delayed", name)

		f.Delayed = true
		data, err := f.MarshalJobData()
		require.NoError(t, err, name)
		assert.Contains(t, string(data), `{"type":"t","delayed":true,"body`, name)
		var back framedPayload
		require.NoError(t, back.UnmarshalJobData(data), name)
		require.NoError(t, back.readErr, name)
		assert.True(t, back.Delayed, name)
		assert.Equal(t, `{"a":1}`, string(back.payload()), name)
	}
}
