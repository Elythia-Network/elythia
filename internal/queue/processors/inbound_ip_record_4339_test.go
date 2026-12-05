package processors_test

import (
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/core/deliveryhealth"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/queue/processors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 配送元の IP は、署名を確かめた配送を処理するたびに数える (#4339)。処理の結果は待たない
// ので、処理が失敗し続ける配送の送り元も残る (再試行のたびに数える)。同じ配送の再投函は
// 判定で捨てるので数えない。
func TestInboxProcessor_RecordsInboundIPPerProcessedDelivery(t *testing.T) {
	payload, v, host := signedInboxFixture(t, []byte(`{"id":"https://remote.example/follows/ip1","type":"Follow","actor":"https://remote.example/users/alice"}`))
	payload.RemoteIP = "203.0.113.7"
	fail := true
	stub := &stubFedProcessor{returnFn: func([]byte) error {
		if fail {
			return errors.New("db down")
		}
		return nil
	}}
	recorder := newCapabilityRecorderStub()
	guard := newMemReplayGuard()
	p := processors.NewInboxProcessor(stub, v, nil, nil, nil, guard)
	p.SetSignatureCapabilityRecorder(recorder)

	require.Error(t, runInbox(t, p, payload))
	assert.Equal(t, []string{host + " 203.0.113.7"}, recorder.ips, "処理が失敗した配送の送り元を残していない")

	fail = false
	require.NoError(t, runInbox(t, p, payload))
	assert.Len(t, recorder.ips, 2, "再試行も処理した回数に数える")

	// 成功した後の同じ配送の再投函は捨てるので、数えない。
	require.NoError(t, runInbox(t, p, payload))
	assert.Len(t, recorder.ips, 2, "再投函した配送の IP を数えた")
}

// 対応していない種類として受理した配送も、署名を確かめた配送なので数える (#4339)。
func TestInboxProcessor_RecordsInboundIPForUnsupportedActivity(t *testing.T) {
	payload, v, host := signedInboxFixture(t, []byte(`{"id":"https://remote.example/x/1","type":"Arrive","actor":"https://remote.example/users/alice"}`))
	payload.RemoteIP = "203.0.113.8"
	stub := &stubFedProcessor{returnFn: func([]byte) error { return federation.ErrUnsupportedActivity }}
	recorder := newCapabilityRecorderStub()
	p := processors.NewInboxProcessor(stub, v, nil, nil, nil, nil)
	p.SetSignatureCapabilityRecorder(recorder)

	require.NoError(t, runInbox(t, p, payload))
	assert.Equal(t, []string{host + " 203.0.113.8"}, recorder.ips)
}

// 署名者と本文の actor が合わない (認可に失敗した) 配送は数えない (#4339)。
func TestInboxProcessor_DoesNotRecordInboundIPForUnauthorizedActor(t *testing.T) {
	payload, v, _ := signedInboxFixture(t, []byte(`{"id":"https://other.example/follows/1","type":"Follow","actor":"https://other.example/users/mallory"}`))
	payload.RemoteIP = "203.0.113.9"
	recorder := newCapabilityRecorderStub()
	p := processors.NewInboxProcessor(&stubFedProcessor{}, v, nil, nil, nil, nil)
	p.SetSignatureCapabilityRecorder(recorder)
	tel := &recordingTelemetry{}
	p.SetDeliveryTelemetry(tel)

	_ = runInbox(t, p, payload)
	// 署名の検証を通って、認可の段で落ちたことを確かめる (手前で落ちていたら空振りになる)。
	require.Len(t, tel.outcomes, 1)
	require.Equal(t, deliveryhealth.ClassActorUnauthorized, tel.outcomes[0].Class)
	assert.Empty(t, recorder.ips, "認可に失敗した配送の IP を記録した")
}
