package moderationlog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/bgwork"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

// logUnlessRecentOnce runs one LogUnlessRecent and waits for its background
// check and write.
func logUnlessRecentOnce(t *testing.T, repo *spyRepo, moderatorID, targetUserID string) {
	t.Helper()
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	g := bgwork.New()
	svc := New(repo, gen, g)
	svc.LogUnlessRecent(context.Background(), moderatorID, LogViewUserNotes, UserInfo(&model.User{ID: targetUserID, Username: "u"}), targetUserID, 10*time.Minute)
	require.Zero(t, g.Stop(context.Background()))
}

// seedLog stores a viewUserNotes entry written at the given time.
func seedLog(t *testing.T, repo *spyRepo, moderatorID, targetUserID string, at time.Time) {
	t.Helper()
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	repo.logs = append(repo.logs, &model.ModerationLog{
		ID:     gen.Generate(at),
		UserID: moderatorID,
		Type:   string(LogViewUserNotes),
		Info:   datatypes.JSON(`{"userId":"` + targetUserID + `"}`),
	})
}

func TestLogUnlessRecent_WritesTheFirstEntry(t *testing.T) {
	repo := &spyRepo{}
	logUnlessRecentOnce(t, repo, "mod", "target")
	logs := repo.snapshot()
	require.Len(t, logs, 1)
	assert.Equal(t, "mod", logs[0].UserID)
	assert.Equal(t, string(LogViewUserNotes), logs[0].Type)
	assert.JSONEq(t, `{"userId":"target","userUsername":"u","userHost":null}`, string(logs[0].Info))
}

// An entry by the same moderator for the same user within the window
// suppresses the new one.
func TestLogUnlessRecent_SkipsWithinTheWindow(t *testing.T) {
	repo := &spyRepo{}
	seedLog(t, repo, "mod", "target", time.Now().Add(-9*time.Minute))
	logUnlessRecentOnce(t, repo, "mod", "target")
	assert.Len(t, repo.snapshot(), 1)
}

// Older entries, other moderators and other users do not suppress it.
func TestLogUnlessRecent_WritesOutsideTheWindowOrForOthers(t *testing.T) {
	for _, tc := range []struct {
		name              string
		moderator, target string
		age               time.Duration
	}{
		{"older than the window", "mod", "target", 11 * time.Minute},
		{"another moderator", "mod2", "target", time.Minute},
		{"another user", "mod", "target2", time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &spyRepo{}
			seedLog(t, repo, tc.moderator, tc.target, time.Now().Add(-tc.age))
			logUnlessRecentOnce(t, repo, "mod", "target")
			assert.Len(t, repo.snapshot(), 2)
		})
	}
}

// A failed check writes the entry: a duplicate is better than a gap.
func TestLogUnlessRecent_WritesWhenTheCheckFails(t *testing.T) {
	repo := &spyRepo{recentErr: errors.New("connection reset")}
	logUnlessRecentOnce(t, repo, "mod", "target")
	assert.Len(t, repo.snapshot(), 1)
}

func TestLogUnlessRecent_NilServiceIsNoop(t *testing.T) {
	var svc *Service
	assert.NotPanics(t, func() {
		svc.LogUnlessRecent(context.Background(), "mod", LogViewUserNotes, nil, "target", time.Minute)
	})
}
