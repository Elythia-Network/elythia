package repository

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// TestNoteQuoteRepositories_ReadThePrimary pins that the quote records are read
// back from the primary, so a replica that has not caught up yet neither hides
// a new row nor returns the state before the update.
//
// レプリカの遅延は、同じ DB の中の空の schema で模す (note_primary_test.go と同じ形)。
func TestNoteQuoteRepositories_ReadThePrimary(t *testing.T) {
	replicaSchema := "repo_note_quote_replica"
	require.NoError(t, testDB.Exec("CREATE SCHEMA IF NOT EXISTS "+replicaSchema).Error)
	t.Cleanup(func() { testDB.Exec("DROP SCHEMA IF EXISTS " + replicaSchema + " CASCADE") })
	var primarySchema string
	require.NoError(t, testDB.Raw("SELECT current_schema()").Scan(&primarySchema).Error)
	for _, table := range []string{"note_quote_request", "note_quote_authorization"} {
		require.NoError(t, testDB.Exec(fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s."%s" (LIKE "%s"."%s" INCLUDING ALL)`,
			replicaSchema, table, primarySchema, table)).Error)
	}
	gdb := openWithReplicaSchema(t, primarySchema, replicaSchema)

	seedUser(t, "qp_author")
	seedUser(t, "qp_quoter")
	seedQuoteAuthNote(t, "qp_note", "qp_author")

	requests := NewNoteQuoteRequestRepository(gdb)
	const requestURI, approvalURI = "https://local.example/notes/qp_note#quote-request", "https://remote.example/approvals/qp"
	q, err := requests.Ensure("qp_note", requestURI, time.Now())
	require.NoError(t, err)
	assert.Equal(t, "qp_note", q.NoteID)

	// テストの前提: 素の SELECT はレプリカへ振られて空振りする。
	var onReplica []model.NoteQuoteRequest
	require.NoError(t, gdb.Find(&onReplica).Error)
	require.Empty(t, onReplica)

	q, err = requests.FindByRequestURI(requestURI)
	require.NoError(t, err)
	assert.Equal(t, "qp_note", q.NoteID)

	needSend, err := requests.MarkAccepted("qp_note", approvalURI)
	require.NoError(t, err)
	assert.True(t, needSend, "the Update carrying the approval must be delivered")
	rows, err := requests.ListByApprovalURI(approvalURI, 10)
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	needSend, err = requests.MarkRevoked("qp_note")
	require.NoError(t, err)
	assert.True(t, needSend, "the Update withdrawing the approval must be delivered")

	authorizations := NewNoteQuoteAuthorizationRepository(gdb)
	a, err := authorizations.Ensure(&model.NoteQuoteAuthorization{
		ID: "qp_auth", NoteID: "qp_note", QuoterID: "qp_quoter", QuotingURI: "https://remote.example/notes/qp",
	})
	require.NoError(t, err)
	assert.Equal(t, "qp_auth", a.ID)
	a, err = authorizations.FindByIDAndNoteID("qp_auth", "qp_note")
	require.NoError(t, err)
	assert.Equal(t, "qp_quoter", a.QuoterID)
}
