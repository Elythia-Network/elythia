package drive_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/drive"
	"github.com/elythia-network/elythia/internal/model"
)

// panickingProcessor panics while the alternate images are being made.
type panickingProcessor struct{ drive.ImageProcessor }

func (panickingProcessor) GenerateThumbnail([]byte, string) (*drive.ProcessedImage, error) {
	panic("decoder bug")
}

// panickingDetector panics after every object has been written.
type panickingDetector struct{}

func (panickingDetector) Detect(context.Context, []byte, string) (float64, error) {
	panic("detector bug")
}

// deadPutStorage fails every write.
type deadPutStorage struct {
	*drive.LocalStorage
	deleted int
}

func (s *deadPutStorage) Put(string, io.Reader) (string, error) { return "", io.ErrClosedPipe }

func (s *deadPutStorage) Delete(string) error {
	s.deleted++
	return nil
}

// A panic on the way must not leave objects no drive_file row owns.
func TestUpload_PanicLeavesNoObjects(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2100, 8)) // webpublic も作られる大きさ
	img.Set(1, 1, color.NRGBA{R: 255, A: 255})
	var body bytes.Buffer
	require.NoError(t, png.Encode(&body, img))

	for _, tt := range []struct {
		name string
		prep func(*drive.Service)
		want string
	}{
		{"while making the alternate images", func(s *drive.Service) {
			s.SetImageProcessor(panickingProcessor{drive.NewDefaultImageProcessor()})
		}, "decoder bug"},
		{"after the alternate images were stored", func(s *drive.Service) {
			s.SetImageProcessor(drive.NewDefaultImageProcessor())
			s.SetSensitiveDetection(panickingDetector{}, drive.SensitiveConfig{Detection: "all", Sensitivity: "medium", SetFlagAutomatically: true})
		}, "detector bug"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			svc, fileRepo := newSvcWithStorage(t, drive.NewLocalStorage(dir, "https://example.com/files"))
			tt.prep(svc)
			assert.PanicsWithValue(t, tt.want, func() {
				_, _ = svc.Upload(context.Background(), drive.UploadInput{User: &model.User{ID: "u1"}, Body: body.Bytes(), Name: "a.png"})
			})
			assert.Empty(t, fileRepo.Files)
			assert.Empty(t, storedFiles(t, dir))
		})
	}

	t.Run("a write that failed is not deleted", func(t *testing.T) {
		st := &deadPutStorage{LocalStorage: drive.NewLocalStorage(t.TempDir(), "https://example.com/files")}
		svc, _ := newSvcWithStorage(t, st)
		svc.SetImageProcessor(panickingProcessor{drive.NewDefaultImageProcessor()})
		// 書き込みの失敗が先に届くと代替画像を作らずに戻るので、panic は問わない。
		func() {
			defer func() { _ = recover() }()
			_, _ = svc.Upload(context.Background(), drive.UploadInput{User: &model.User{ID: "u1"}, Body: body.Bytes(), Name: "a.png"})
		}()
		assert.Zero(t, st.deleted)
	})
}

// A successful upload keeps everything it stored.
func TestUpload_KeepsStoredObjects(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2100, 8)) // webpublic も作られる大きさ
	var body bytes.Buffer
	require.NoError(t, png.Encode(&body, img))
	dir := t.TempDir()
	svc, fileRepo := newSvcWithStorage(t, drive.NewLocalStorage(dir, "https://example.com/files"))
	svc.SetImageProcessor(drive.NewDefaultImageProcessor())
	f, err := svc.Upload(context.Background(), drive.UploadInput{User: &model.User{ID: "u1"}, Body: body.Bytes(), Name: "a.png"})
	require.NoError(t, err)
	require.NotNil(t, f.ThumbnailAccessKey)
	assert.Len(t, fileRepo.Files, 1)
	require.NotNil(t, f.WebpublicAccessKey)
	assert.Len(t, storedFiles(t, dir), 3)
}
