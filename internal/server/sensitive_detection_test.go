package server

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coredrive "github.com/elythia-network/elythia/internal/core/drive"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// alwaysSensitive is a detector that judges every file sensitive.
type alwaysSensitive struct{}

func (alwaysSensitive) Detect(context.Context, []byte, string) (float64, error) { return 1, nil }

// Detection keeps working after a startup that could not read meta (#4581).
func TestWireSensitiveDetection_SurvivesMetaFailureAtStartup(t *testing.T) {
	var officialCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		officialCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	var img bytes.Buffer
	require.NoError(t, png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 4, 4))))

	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{
		ID:                                 "x",
		SensitiveMediaDetection:            "all",
		SensitiveMediaDetectionSensitivity: "medium",
		SetSensitiveFlagAutomatically:      true,
		MediaSilencedHosts:                 model.StringArray{"silenced.example"},
	}
	metaRepo.FetchErr = errors.New("db down")
	svc := coredrive.NewService(testutil.NewMockDriveFileRepository(), testutil.NewMockDriveFolderRepository(),
		coredrive.NewLocalStorage(t.TempDir(), "https://example.test/files"), testIDGen(t), nil, nil, nil, nil)
	wireSensitiveDetection(svc, metaRepo, alwaysSensitive{}, coredrive.NewOfficialDetector(srv.Client()))

	upload := func(user *model.User) bool {
		t.Helper()
		f, err := svc.Upload(context.Background(), coredrive.UploadInput{User: user, Body: img.Bytes(), Name: "x.png", Force: true})
		require.NoError(t, err)
		return f.IsSensitive
	}
	host := "silenced.example"
	local, silenced := &model.User{ID: "local"}, &model.User{ID: "remote", Host: &host}

	// 読めないうちは、設定が分からないので判定しない。
	assert.False(t, upload(local))

	metaRepo.FetchErr = nil
	assert.True(t, upload(local), "the detector must be wired")
	metaRepo.Meta.SensitiveMediaDetection = "none"
	assert.False(t, upload(local), "the settings must follow meta")
	assert.True(t, upload(silenced), "mediaSilencedHosts must be read from meta")

	metaRepo.Meta.SensitiveMediaDetection = "all"
	metaRepo.Meta.SensitiveMediaDetectionAPIURL = &srv.URL
	upload(local)
	assert.Equal(t, int64(1), officialCalls.Load(), "the official detector must be wired")
}

// The settings read at startup stand in while meta cannot be read.
func TestWireSensitiveDetection_FallsBackToStartupSettings(t *testing.T) {
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x", MediaSilencedHosts: model.StringArray{"silenced.example"}}
	svc := coredrive.NewService(testutil.NewMockDriveFileRepository(), testutil.NewMockDriveFolderRepository(),
		coredrive.NewLocalStorage(t.TempDir(), "https://example.test/files"), testIDGen(t), nil, nil, nil, nil)
	wireSensitiveDetection(svc, metaRepo, nil, coredrive.NewOfficialDetector(http.DefaultClient))
	metaRepo.FetchErr = errors.New("db down")

	host := "silenced.example"
	f, err := svc.Upload(context.Background(), coredrive.UploadInput{User: &model.User{ID: "remote", Host: &host}, Body: []byte("body"), Name: "x.bin"})
	require.NoError(t, err)
	assert.True(t, f.IsSensitive)
}
