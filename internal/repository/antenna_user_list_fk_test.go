package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

type antennaListFK struct {
	Name       string `gorm:"column:conname"`
	DeleteRule string `gorm:"column:confdeltype"`
	RefTable   string `gorm:"column:reftable"`
}

// antennaUserListFKs lists the foreign keys of antenna.userListId in the
// current schema (pg_constraint は全 schema の行を返すので絞る。#2777)。
func antennaUserListFKs(t *testing.T) []antennaListFK {
	t.Helper()
	var rows []antennaListFK
	require.NoError(t, testDB.Raw(`
		SELECT c.conname, c.confdeltype::text AS confdeltype, f.relname AS reftable
		FROM pg_constraint c
		JOIN pg_class r ON r.oid = c.conrelid
		JOIN pg_class f ON f.oid = c.confrelid
		JOIN pg_namespace n ON n.oid = r.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
		WHERE n.nspname = current_schema()
		  AND r.relname = 'antenna'
		  AND a.attname = 'userListId'
		  AND c.contype = 'f'
		ORDER BY c.conname`).Scan(&rows).Error)
	return rows
}

// #4574: antenna.userListId には、本家と同じ名前の user_list への外部キー
// (ON DELETE CASCADE) がある。リストを消すと、それを受信元にしたアンテナも消える。
//
// **migration をテストの中で流し直す** (000139 のテストと同じ理由)。
func TestMigration000210_AntennaUserListFKLikeUpstream(t *testing.T) {
	up := migrationSQL(t, "000210_antenna_user_list_fk.up.sql")
	down := migrationSQL(t, "000210_antenna_user_list_fk.down.sql")
	want := []antennaListFK{{"FK_709d7d32053d0dd7620f678eeb9", "c", "user_list"}}

	require.NoError(t, testDB.Exec(down).Error)
	t.Cleanup(func() {
		if err := testDB.Exec(up).Error; err != nil {
			t.Errorf("000210 の up で schema を戻せなかった: %v", err)
		}
	})
	assert.Empty(t, antennaUserListFKs(t), "down は外部キーを落とす")

	user := insertTestUser(t, "u_antfk_1", "antfkuser1")
	defer cleanupUser(t, user.ID)
	lists := NewUserListRepository(testDB)
	list := &model.UserList{ID: "l_antfk_1", UserID: user.ID, Name: "list"}
	require.NoError(t, lists.Create(list))

	// 外部キーが無い間に書けた値。
	ghost := "l_antfk_ghost"
	fixtures := []struct {
		id     string
		src    model.AntennaSource
		listID *string
	}{
		{"a_antfk_ok", model.AntennaSourceList, &list.ID},
		{"a_antfk_ghost", model.AntennaSourceList, &ghost},
		{"a_antfk_empty", model.AntennaSourceList, ptrString("")},
		{"a_antfk_none", model.AntennaSourceList, nil},
		{"a_antfk_all", model.AntennaSourceAll, &ghost},
	}
	for _, f := range fixtures {
		a := newTestAntenna(f.id, user.ID, f.id)
		a.Src, a.UserListID = f.src, f.listID
		require.NoError(t, testDB.Create(a).Error)
		defer cleanupAntenna(t, f.id)
	}
	// 残っているアンテナと、その userListId (NULL は "NULL")。
	remaining := func() map[string]string {
		var rows []model.Antenna
		require.NoError(t, testDB.Where(`"userId" = ?`, user.ID).Find(&rows).Error)
		out := map[string]string{}
		for _, a := range rows {
			out[a.ID] = "NULL"
			if a.UserListID != nil {
				out[a.ID] = *a.UserListID
			}
		}
		return out
	}

	require.NoError(t, testDB.Exec(up).Error)
	assert.Equal(t, want, antennaUserListFKs(t))
	assert.Equal(t, map[string]string{
		"a_antfk_ok":    list.ID,
		"a_antfk_empty": "NULL",
		"a_antfk_none":  "NULL",
		"a_antfk_all":   "NULL",
	}, remaining(), "無いリストを受信元にしたアンテナだけを消す")

	// TS 版から引き継いだ DB: 本家の制約が既にある。流しても失敗せず、重複も作らない。
	require.NoError(t, testDB.Exec(up).Error)
	assert.Equal(t, want, antennaUserListFKs(t))

	// リストを消すと、それを受信元にしたアンテナだけが消える。
	require.NoError(t, lists.Delete(list.ID))
	assert.Equal(t, map[string]string{
		"a_antfk_empty": "NULL",
		"a_antfk_none":  "NULL",
		"a_antfk_all":   "NULL",
	}, remaining())
}
