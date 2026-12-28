package server

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// The relation snapshots of a streaming connection are read again only when a
// relation changes, right after the write. They must come from the primary: a
// lagging replica would leave the old lists on the connection (#4644).
//
// レプリカの遅れは、同じ DB の中の空の schema で模す (repository の
// note_primary_test.go と同じ形)。
func TestStreamRelationSnapshots_ReadThePrimary(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)
	var primarySchema string
	require.NoError(t, db.Raw("SELECT current_schema()").Scan(&primarySchema).Error)
	const replicaSchema = "server_stream_relation_replica"
	require.NoError(t, db.Exec("CREATE SCHEMA IF NOT EXISTS "+replicaSchema).Error)
	t.Cleanup(func() { db.Exec("DROP SCHEMA IF EXISTS " + replicaSchema + " CASCADE") })
	for _, table := range []string{"muting", "renote_muting", "blocking", "following", "channel_muting"} {
		require.NoError(t, db.Exec(fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s."%s" (LIKE "%s"."%s" INCLUDING ALL)`,
			replicaSchema, table, primarySchema, table)).Error)
	}
	open := func(schema string) gorm.Dialector {
		return postgres.New(postgres.Config{DSN: testutil.TestDSNForSchema(schema), PreferSimpleProtocol: true})
	}
	gdb, err := gorm.Open(open(primarySchema), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, gdb.Use(dbresolver.Register(dbresolver.Config{
		Replicas: []gorm.Dialector{open(replicaSchema)},
	})))

	const viewer, other, channel = "srp_viewer", "srp_other", "srp_channel"
	clean := func() {
		db.Exec(`DELETE FROM "channel" WHERE id = ?`, channel)
		db.Exec(`DELETE FROM "user" WHERE id IN ?`, []string{viewer, other})
	}
	clean()
	t.Cleanup(clean)
	for _, row := range []any{
		&model.User{ID: viewer, Username: viewer, UsernameLower: viewer},
		&model.User{ID: other, Username: other, UsernameLower: other},
		&model.Channel{ID: channel, Name: "c"},
		&model.Muting{ID: "srp_m", MuterID: viewer, MuteeID: other},
		&model.RenoteMuting{ID: "srp_r", MuterID: viewer, MuteeID: other},
		&model.Blocking{ID: "srp_b", BlockerID: other, BlockeeID: viewer},
		&model.Following{ID: "srp_f", FollowerID: viewer, FolloweeID: other, WithReplies: true},
		&model.ChannelMuting{ID: "srp_cm", UserID: viewer, ChannelID: channel},
	} {
		require.NoError(t, db.Create(row).Error)
	}

	// 前提: 普通の repository の読み取りはレプリカへ行き、まだ届いていない。
	onReplica, err := repository.NewMutingRepository(gdb).ListMuteeIDs(viewer)
	require.NoError(t, err)
	require.Empty(t, onReplica)

	repos := newStreamRelationRepos(gdb, nil)
	mutes := &muteBlockSnapshotAdapter{
		muting: repos.muting, blocking: repos.blocking, renoteMuting: repos.renoteMuting, channelMuting: repos.channelMuting,
	}
	// 2 回読むのは、使い回しても条件が積み重ならず、読み先も変わらないことを見るため。
	for range 2 {
		snap := mutes.MuteBlockSnapshotForUser(viewer)
		assert.Contains(t, snap.Muting, other)
		assert.Contains(t, snap.BlockingMe, other)
		assert.Contains(t, snap.RenoteMuting, other)
		assert.Contains(t, snap.MutingChannels, channel)
		assert.Equal(t, map[string]bool{other: true},
			(&followingSnapshotAdapter{repo: repos.following}).FollowingSnapshotForUser(viewer))
	}
}
