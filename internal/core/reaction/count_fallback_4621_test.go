package reaction

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #4621: a count Redis certainly did not take goes to the DB.
func TestSwitchableWriter_WritesToTheDBWhenRedisDidNotTakeIt(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		w, repo, mr, _ := newSwitchableForTest(t, true)
		mr.SetError("OOM command not allowed when used memory > 'maxmemory'.")
		require.NoError(t, w.Increment("n1", "a", 1))
		assert.Equal(t, 1, repo.count("n1", "a"))
		mr.SetError("")
		assert.False(t, mr.Exists(bufferKeyPrefix+"n1"))
	})
	t.Run("unreachable", func(t *testing.T) {
		w, repo, mr, _ := newSwitchableForTest(t, true)
		mr.Close()
		require.NoError(t, w.Increment("n1", "a", 1))
		assert.Equal(t, 1, repo.count("n1", "a"))
	})
	t.Run("the DB fails too", func(t *testing.T) {
		w, repo, mr, _ := newSwitchableForTest(t, true)
		mr.SetError("READONLY You can't write against a read only replica.")
		repo.fail = map[string]error{"a": assert.AnError}
		err := w.Increment("n1", "a", 1)
		require.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "READONLY")
	})
}

// #4621: when Redis closes the connection without an answer, the count may have
// been added. It is sent once and not written anywhere else.
func TestSwitchableWriter_DoesNotRepeatAnUnknownWrite(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	sent := make(chan struct{}, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					if bytes.Contains(bytes.ToLower(buf[:n]), []byte("hincrby")) {
						sent <- struct{}{}
						return
					}
					// 接続の準備 (HELLO など) は、知らないコマンドとして断る。
					for range bytes.Count(buf[:n], []byte("*")) {
						_, _ = c.Write([]byte("-ERR unknown command\r\n"))
					}
				}
			}()
		}
	}()
	rdb := redis.NewClient(&redis.Options{Addr: ln.Addr().String(), Protocol: 2, DisableIdentity: true, ReadTimeout: time.Second})
	t.Cleanup(func() { _ = rdb.Close() })
	repo := newCountingNoteRepo()
	w := NewSwitchableWriter(rdb, repo, true)

	require.Error(t, w.Increment("n1", "a", 1))
	assert.Len(t, sent, 1, "the command must be sent once")
	assert.Zero(t, repo.count("n1", "a"))
}

// #4621: a count the DB refused waits in Redis for the next flush.
func TestSwitchableWriter_BuffersWhatTheDBRefused(t *testing.T) {
	for _, tt := range []struct {
		name     string
		err      error
		buffered bool
	}{
		{"refused", &pgconn.PgError{Code: "57P03"}, true},
		{"not connected", &pgconn.ConnectError{}, true},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, true},
		{"read-only after a switchover", &pgconn.PgError{Code: "25006"}, true},
		{"not sent", driver.ErrBadConn, true},
		{"value the column cannot hold", &pgconn.PgError{Code: "22P05"}, false},
		{"no permission", &pgconn.PgError{Code: "42501"}, false},
		{"commit of unknown outcome", &pgconn.PgError{Code: "40003"}, false},
		{"connection lost behind a pooler", &pgconn.PgError{Code: "08P01"}, false},
		{"unknown outcome", errors.New("unexpected EOF"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, repo, mr, clock := newSwitchableForTest(t, false)
			clock.advance(BufferDrainWindow + time.Second)
			require.False(t, w.NeedsFlush())
			repo.fail = map[string]error{"a": tt.err}

			err := w.Increment("n1", "a", 1)
			assert.Equal(t, tt.buffered, mr.Exists(bufferKeyPrefix+"n1"))
			assert.Equal(t, tt.buffered, w.NeedsFlush())
			assert.Equal(t, tt.buffered, w.HasLeftCounts())
			if !tt.buffered {
				require.ErrorIs(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			repo.fail = nil
			require.NoError(t, w.Flush(context.Background()))
			assert.Equal(t, 1, repo.count("n1", "a"))
		})
	}
	t.Run("Redis fails too", func(t *testing.T) {
		w, repo, mr, _ := newSwitchableForTest(t, false)
		w.SkipStartupDrain()
		mr.SetError("OOM")
		refused := &pgconn.PgError{Code: "57P03"}
		repo.fail = map[string]error{"a": refused}
		err := w.Increment("n1", "a", 1)
		require.ErrorIs(t, err, refused)
		assert.ErrorContains(t, err, "OOM")
		// 書けない Redis を、以後の読みで待たせない。
		assert.False(t, w.NeedsFlush())
		assert.False(t, w.HasLeftCounts())
	})
}

func TestNotBuffered(t *testing.T) {
	assert.True(t, notBuffered(redis.ErrPoolTimeout))
	assert.True(t, notBuffered(redis.ErrClosed))
	assert.True(t, notBuffered(&net.OpError{Op: "dial", Err: assert.AnError}))
	assert.False(t, notBuffered(&net.OpError{Op: "read", Err: assert.AnError}))
	assert.False(t, notBuffered(context.DeadlineExceeded))
}
