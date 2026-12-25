package drive

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coredrive "github.com/elythia-network/elythia/internal/core/drive"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/testutil"
)

// An image over the decode budget is answered with Elythia's own error, as a
// 400: a 413 would be shown by the client as "exceeds the file size limit"
// (#4551).
func TestFilesCreate_ImageOverTheDecodeBudget(t *testing.T) {
	h, fileRepo := newHandlerWithPolicy(t, map[string]any{"maxFileSizeMb": 100})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 8, 8))))
	b := buf.Bytes()
	// IHDR の寸法を、画素数の上限 (0x3FFF^2) を 1 行だけ超える値に書き換える。
	binary.BigEndian.PutUint32(b[16:20], 0x3FFF)
	binary.BigEndian.PutUint32(b[20:24], 0x4000)
	binary.BigEndian.PutUint32(b[29:33], crc32.ChecksumIEEE(b[12:29]))

	c, rec := newMultipartReq(t, "big.png", string(b), nil)
	setUser(c, "u1")
	require.NoError(t, h.FilesCreate(c))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "IMAGE_TOO_LARGE_TO_PROCESS")
	assert.Contains(t, rec.Body.String(), "ec0ee40a-bbe8-4343-9ce5-d9afdcc24e78")
	assert.Empty(t, fileRepo.Files)
}

// disconnectingStorage fails every write, after the client went away.
type disconnectingStorage struct {
	coredrive.Storage
	disconnect context.CancelFunc
}

func (s *disconnectingStorage) Put(string, io.Reader) (string, error) {
	s.disconnect()
	return "", errors.New("storage down")
}

// A storage fault stays an error in the log even if the client gave up waiting
// first: a slow storage makes both happen together.
func TestFilesCreate_StorageFaultAfterDisconnectIsLoggedAsAnError(t *testing.T) {
	logs := captureLogs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	svc := coredrive.NewService(testutil.NewMockDriveFileRepository(), testutil.NewMockDriveFolderRepository(),
		&disconnectingStorage{Storage: coredrive.NewLocalStorage(t.TempDir(), ""), disconnect: cancel}, idGen, nil, nil, nil, nil)
	h := NewHandler(svc, idGen, nil, nil, nil)

	c, rec := newMultipartReq(t, "a.txt", "hello", nil)
	setUser(c, "u1")
	c.SetRequest(c.Request().WithContext(ctx))
	require.NoError(t, h.FilesCreate(c))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, logs.String(), "level=ERROR")
	assert.NotContains(t, logs.String(), "abandoned")
}

// captureLogs sends the default logger to a buffer until the test ends.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

// A request that went away during the upload is not logged as a failure of
// ours: the default branch logs at error level, which is for storage faults.
func TestFilesCreate_AbandonedUploadIsNotLoggedAsAnError(t *testing.T) {
	h, fileRepo := newHandlerWithPolicy(t, map[string]any{"maxFileSizeMb": 100})
	logs := captureLogs(t)

	// 切れた ctx では、Upload は始めずに ctx のエラーで戻る (#4553)。
	avif := append([]byte{0, 0, 0, 0x1c, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f', 0, 0, 0, 0, 'a', 'v', 'i', 'f', 'm', 'i', 'f', '1', 'm', 'i', 'a', 'f'}, make([]byte, 64)...)
	c, rec := newMultipartReq(t, "a.avif", string(avif), nil)
	setUser(c, "u1")
	ctx, cancel := context.WithCancel(c.Request().Context())
	cancel()
	c.SetRequest(c.Request().WithContext(ctx))
	require.NoError(t, h.FilesCreate(c))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "upload abandoned by the client")
	assert.NotContains(t, logs.String(), "level=ERROR")
	assert.Empty(t, fileRepo.Files)
}
