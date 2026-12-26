package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// statementLog keeps every statement GORM traces.
type statementLog struct {
	logger.Interface
	stmts []string
}

func (l *statementLog) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *statementLog) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	l.stmts = append(l.stmts, sql)
}

// 記録済みの組では、読み取り 1 回だけで終える (#4585)。
func TestHashtagRepository_RecordKnownPairOnlyReads(t *testing.T) {
	const name = "tag4585known"
	cleanupHashtag(t, name)
	rec := &statementLog{Interface: logger.Discard}
	repo := NewHashtagRepository(testDB.Session(&gorm.Session{Logger: rec}))
	require.NoError(t, repo.RecordAttach("h4585a", name, "u_ht_known", true))
	require.Contains(t, strings.Join(rec.stmts, "\n"), "UPDATE", "the first record counts the user")

	rec.stmts = nil
	require.NoError(t, repo.RecordAttach("h4585b", name, "u_ht_known", true))
	require.Len(t, rec.stmts, 1)
	assert.Contains(t, rec.stmts[0], `SELECT 1 FROM "hashtag_user"`)

	// 別の種類・別の人は、記録済みとして扱わない。
	require.NoError(t, repo.RecordMention("h4585c", name, "u_ht_known", true))
	require.NoError(t, repo.RecordAttach("h4585d", name, "u_ht_other", false))
	h, err := repo.FindByName(name)
	require.NoError(t, err)
	assert.Equal(t, []int{2, 1, 1, 1}, []int{h.AttachedUsersCount, h.AttachedLocalUsersCount, h.AttachedRemoteUsersCount, h.MentionedUsersCount})
	require.Error(t, NewHashtagRepository(cancelledDB(t)).RecordAttach("h4585e", name, "u_ht_known", true))
}
