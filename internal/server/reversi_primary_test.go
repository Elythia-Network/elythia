package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/labstack/echo/v5"
	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	apireversi "github.com/elythia-network/elythia/internal/api/reversi"
	corereversi "github.com/elythia-network/elythia/internal/core/reversi"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

type reversiEventRecorder struct{ types []string }

func (r *reversiEventRecorder) PublishGameEvent(_, eventType string, _ any) {
	r.types = append(r.types, eventType)
}

// The reversi operations read a game, decide on it and write the whole row
// back, so a lagging replica must not answer the read (#4650). black moves
// first; 19 and 18 are its first move and white's answer.
func TestReversi_DoesNotActOnWhatALaggingReplicaShows(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)
	const replica = "server_reversi_replica"
	gdb := openWithEmptyReplica(t, db, replica, "user", "reversi_game")

	const black, white = "rvp_black", "rvp_white"
	clean := func() { db.Exec(`DELETE FROM "user" WHERE id IN ?`, []string{black, white}) }
	clean()
	t.Cleanup(clean)
	for _, u := range []string{black, white} {
		require.NoError(t, db.Create(&model.User{ID: u, Username: u, UsernameLower: u}).Error)
	}

	ctx := context.Background()
	type table struct {
		id     string
		svc    *corereversi.Service
		events *reversiEventRecorder
	}
	// received は、レプリカに作った時点の行が届いているかどうか。
	setup := func(t *testing.T, id string, started, received bool) table {
		t.Helper()
		rc := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
		t.Cleanup(func() { _ = rc.Close() })
		g := &model.ReversiGame{
			ID: id, User1ID: black, User2ID: white, BW: "1", TimeLimitForEachTurn: 90, Logs: []byte("[]"),
			Map: model.StringArray{"--------", "--------", "--------", "---wb---", "---bw---", "--------", "--------", "--------"},
		}
		if started {
			now, one := time.Now(), 1
			g.IsStarted, g.StartedAt, g.Black, g.User1Ready, g.User2Ready = true, &now, &one, true, true
		}
		require.NoError(t, db.Create(g).Error)
		if received {
			require.NoError(t, db.Exec(`INSERT INTO `+replica+`."reversi_game" SELECT * FROM "reversi_game" WHERE id = ?`, id).Error)
		}
		events := &reversiEventRecorder{}
		return table{id, corereversi.NewService(repository.NewReversiRepository(gdb), events, rc), events}
	}
	stored := func(t *testing.T, id string) (*model.ReversiGame, []int) {
		t.Helper()
		var g model.ReversiGame
		require.NoError(t, db.Where("id = ?", id).First(&g).Error)
		return &g, movePositions(t, g.Logs)
	}

	// 前提: 普通の読み取りはレプリカへ行き、まだ届いていない行は見えない。
	setup(t, "rvp_premise", false, false)
	var seen model.ReversiGame
	require.ErrorIs(t, gdb.Where("id = ?", "rvp_premise").First(&seen).Error, gorm.ErrRecordNotFound)

	t.Run("a player gets ready right after the game is created", func(t *testing.T) {
		g := setup(t, "rvp_new", false, false)
		assert.NoError(t, g.svc.UpdateReady(ctx, g.id, black, true))
	})
	t.Run("the game starts when both are ready", func(t *testing.T) {
		g := setup(t, "rvp_ready", false, true)
		require.NoError(t, g.svc.UpdateReady(ctx, g.id, black, true))
		require.NoError(t, g.svc.UpdateReady(ctx, g.id, white, true))
		row, _ := stored(t, g.id)
		assert.True(t, row.IsStarted)
		assert.Contains(t, g.events.types, "started")
	})
	t.Run("the opponent answers a move at once", func(t *testing.T) {
		g := setup(t, "rvp_answer", true, true)
		require.NoError(t, g.svc.PutStone(ctx, g.id, black, 19, ""))
		assert.NoError(t, g.svc.PutStone(ctx, g.id, white, 18, ""))
		_, moves := stored(t, g.id)
		assert.Equal(t, []int{19, 18}, moves)
	})
	t.Run("a player cannot move twice", func(t *testing.T) {
		g := setup(t, "rvp_twice", true, true)
		require.NoError(t, g.svc.PutStone(ctx, g.id, black, 19, ""))
		assert.ErrorIs(t, g.svc.PutStone(ctx, g.id, black, 26, ""), corereversi.ErrNotYourTurn)
		_, moves := stored(t, g.id)
		assert.Equal(t, []int{19}, moves)
	})
	t.Run("a move does not undo a surrender", func(t *testing.T) {
		g := setup(t, "rvp_surrendered", true, true)
		require.NoError(t, g.svc.Surrender(ctx, g.id, white))
		assert.ErrorIs(t, g.svc.PutStone(ctx, g.id, black, 19, ""), corereversi.ErrAlreadyEnded)
		row, _ := stored(t, g.id)
		assert.True(t, row.IsEnded)
		require.NotNil(t, row.WinnerID)
		assert.Equal(t, black, *row.WinnerID)
	})
	t.Run("a surrender keeps the last move", func(t *testing.T) {
		g := setup(t, "rvp_last", true, true)
		require.NoError(t, g.svc.PutStone(ctx, g.id, black, 19, ""))
		require.NoError(t, g.svc.Surrender(ctx, g.id, white))
		row, moves := stored(t, g.id)
		assert.True(t, row.IsEnded)
		assert.Equal(t, []int{19}, moves)
	})
	t.Run("a move in time does not lose on time", func(t *testing.T) {
		// 最初の手番のタイマーは置いていない (期限が切れたのと同じ)。残っているのは、
		// 手を打ったときに置かれる次の手番のものだけ。
		g := setup(t, "rvp_time", true, true)
		require.NoError(t, g.svc.PutStone(ctx, g.id, black, 19, ""))
		require.NoError(t, g.svc.CheckTimeout(ctx, g.id))
		row, moves := stored(t, g.id)
		assert.False(t, row.IsEnded)
		assert.Equal(t, []int{19}, moves)
	})
	t.Run("the API returns the current board", func(t *testing.T) {
		g := setup(t, "rvp_api", true, true)
		require.NoError(t, g.svc.PutStone(ctx, g.id, black, 19, ""))
		row, _ := stored(t, g.id)
		require.NotNil(t, row.CRC32)
		idGen, err := id.NewGenerator("aidx")
		require.NoError(t, err)
		h := apireversi.NewHandler(repository.NewReversiRepository(gdb), idGen, entity.NewPacker(nil, entity.PackerDeps{}), nil)
		call := func(handler echo.HandlerFunc, body string) map[string]any {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			require.NoError(t, handler(echo.New().NewContext(req, rec)))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var out map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
			return out
		}
		shown := call(h.ShowGame, `{"gameId":"rvp_api"}`)
		assert.Len(t, shown["logs"], 1)
		assert.NotNil(t, shown["user1"], "the players are read from the primary too")
		assert.Equal(t, map[string]any{"desynced": false}, call(h.Verify, `{"gameId":"rvp_api","crc32":"`+*row.CRC32+`"}`))
		stale := call(h.Verify, `{"gameId":"rvp_api","crc32":"0"}`)
		require.Equal(t, true, stale["desynced"])
		assert.Len(t, stale["game"].(map[string]any)["logs"], 1)
	})
}

// movePositions returns the positions of the moves in a game's logs, whose
// entries are [timeDelta, player, operation, pos].
func movePositions(t *testing.T, logs []byte) []int {
	t.Helper()
	var entries [][]int
	require.NoError(t, json.Unmarshal(logs, &entries))
	positions := make([]int, 0, len(entries))
	for _, e := range entries {
		require.Len(t, e, 4)
		positions = append(positions, e[3])
	}
	return positions
}
