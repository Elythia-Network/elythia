package move

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

type recordingReloads struct{ users []string }

func (r *recordingReloads) PublishMuteBlockReload(userID string) { r.users = append(r.users, userID) }

// 移行先へのミュートの行が既にある人も、長い方の期限で引き継ぐ。
func TestCopyMutings_ExistingMuteOfDestination(t *testing.T) {
	db := testutil.MustOpenTestDB()
	testutil.ApplyMigrations(db)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	repo := repository.NewMutingRepository(db)
	newUser := func(t *testing.T) string {
		t.Helper()
		uid := idGen.Generate(time.Now())
		name := "cm" + strings.ToLower(uid)
		require.NoError(t, db.Exec(
			`INSERT INTO "user" (id, "updatedAt", username, "usernameLower") VALUES (?, NOW(), ?, ?)`, uid, name, name).Error)
		t.Cleanup(func() { db.Exec(`DELETE FROM "user" WHERE id = ?`, uid) })
		return uid
	}

	at := func(d time.Duration) *time.Time {
		v := time.Now().Add(d).Truncate(time.Millisecond)
		return &v
	}
	expired, soon, later := at(-time.Minute), at(time.Hour), at(48*time.Hour)
	cases := []struct {
		name string
		src  *time.Time
		// hasDst は移行先へのミュートの行があるか。dst はその期限。
		hasDst  bool
		dst     *time.Time
		want    *time.Time
		changed bool
		// newRow は行が作り直される (idが変わる) か。
		newRow bool
	}{
		{name: "no row", src: soon, want: soon, changed: true, newRow: true},
		{name: "expired row, limited mute", src: soon, hasDst: true, dst: expired, want: soon, changed: true, newRow: true},
		{name: "expired row, indefinite mute", src: nil, hasDst: true, dst: expired, want: nil, changed: true, newRow: true},
		{name: "limited row, longer mute", src: later, hasDst: true, dst: soon, want: later, changed: true},
		{name: "limited row, indefinite mute", src: nil, hasDst: true, dst: soon, want: nil, changed: true},
		{name: "limited row, shorter mute", src: soon, hasDst: true, dst: later, want: later},
		{name: "indefinite row, limited mute", src: soon, hasDst: true, dst: nil, want: nil},
		{name: "indefinite row, indefinite mute", src: nil, hasDst: true, dst: nil, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src, dst, muter := newUser(t), newUser(t), newUser(t)
			require.NoError(t, repo.Create(&model.Muting{ID: idGen.Generate(time.Now()), MuterID: muter, MuteeID: src, ExpiresAt: tc.src}))
			oldID := idGen.Generate(time.Now())
			if tc.hasDst {
				require.NoError(t, repo.Create(&model.Muting{ID: oldID, MuterID: muter, MuteeID: dst, ExpiresAt: tc.dst}))
			}
			reloads := &recordingReloads{}
			s := NewService(nil, nil, nil, nil, nil, nil, nil, repo, nil, idGen, reloads)
			s.copyMutings(&model.User{ID: src}, &model.User{ID: dst})

			got, err := repo.FindByPair(muter, dst)
			require.NoError(t, err)
			if tc.want == nil {
				assert.Nil(t, got.ExpiresAt)
			} else if assert.NotNil(t, got.ExpiresAt) {
				assert.WithinDuration(t, *tc.want, *got.ExpiresAt, time.Millisecond)
			}
			assert.Equal(t, tc.newRow, got.ID != oldID)
			if tc.changed {
				assert.Equal(t, []string{muter}, reloads.users)
			} else {
				assert.Empty(t, reloads.users)
			}
		})
	}
}

// 移行先の本人が移行元をミュートしていても、自分へのミュートは作らない。
func TestCopyMutings_SkipsTheDestinationItself(t *testing.T) {
	muter := &recordingMutings{rows: []*model.Muting{
		{ID: "m1", MuterID: "dst", MuteeID: "src"},
		{ID: "m2", MuterID: "alice", MuteeID: "src"},
	}}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	reloads := &recordingReloads{}
	s := NewService(nil, nil, nil, nil, nil, nil, nil, muter, nil, idGen, reloads)
	s.copyMutings(&model.User{ID: "src"}, &model.User{ID: "dst"})

	require.Len(t, muter.written, 1)
	assert.Equal(t, "alice", muter.written[0].MuterID)
	assert.Equal(t, "dst", muter.written[0].MuteeID)
	assert.Equal(t, []string{"alice"}, reloads.users)
}

type recordingMutings struct {
	repository.MutingRepository
	rows, written []*model.Muting
}

func (r *recordingMutings) ListByMutee(string) ([]*model.Muting, error) { return r.rows, nil }

func (r *recordingMutings) CreateOrExtend(m *model.Muting, _ time.Time) (bool, error) {
	r.written = append(r.written, m)
	return true, nil
}
