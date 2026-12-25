package drive_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/drive"
	"github.com/elythia-network/elythia/internal/model"
)

// pngDeclaring returns a valid small PNG whose IHDR is rewritten to declare
// w x h (with the chunk's CRC recomputed). Only its header is consistent.
func pngDeclaring(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 8, 8))))
	b := buf.Bytes()
	// 8 バイトの signature、4 バイトの長さ、"IHDR"、13 バイトの本体、CRC。
	require.Equal(t, "IHDR", string(b[12:16]))
	binary.BigEndian.PutUint32(b[16:20], w)
	binary.BigEndian.PutUint32(b[20:24], h)
	binary.BigEndian.PutUint32(b[29:33], crc32.ChecksumIEEE(b[12:29]))
	return b
}

// jpegFixtureDeclaring reads a JPEG fixture of imagedecode and rewrites the
// dimensions in its first frame header (SOF0 / SOF2) to w x h.
func jpegFixtureDeclaring(t *testing.T, name string, w, h uint16) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "misc", "imagedecode", "testdata", name))
	require.NoError(t, err)
	for i := 2; i+9 < len(b); {
		require.Equal(t, byte(0xFF), b[i], "marker expected at %d", i)
		marker := b[i+1]
		if marker == 0xC0 || marker == 0xC2 {
			// 長さ (2)、精度 (1)、高さ (2)、幅 (2)。
			binary.BigEndian.PutUint16(b[i+5:i+7], h)
			binary.BigEndian.PutUint16(b[i+7:i+9], w)
			return b
		}
		i += 2 + int(binary.BigEndian.Uint16(b[i+2:i+4]))
	}
	t.Fatalf("%s has no frame header", name)
	return nil
}

// storedFiles lists the files left under a local storage directory.
func storedFiles(t *testing.T, dir string) []string {
	t.Helper()
	var left []string
	require.NoError(t, filepath.Walk(dir, func(path string, info os.FileInfo, werr error) error {
		if werr != nil {
			return werr
		}
		if !info.IsDir() {
			left = append(left, path)
		}
		return nil
	}))
	return left
}

// An image whose header declares more memory to decode than the budget allows
// is refused before anything is stored (#4551): stored without a webpublic,
// its original (with its EXIF) would be what the public side serves.
func TestUpload_RefusesImagesOverTheDecodeBudget(t *testing.T) {
	cases := []struct {
		name string
		body []byte
	}{
		// 0x3FFF^2 (268MP) を 1 行だけ超える宣言。
		{"more pixels than the cap", pngDeclaring(t, 0x3FFF, 0x4000)},
		// 81MP。画素数は上限の内側だが、間引きなしのプログレッシブ JPEG は係数を
		// 足すと 1 画素 16 バイトになり、予算 (268MP x 4 バイト) を超える。
		{"progressive JPEG whose coefficients exceed the budget", jpegFixtureDeclaring(t, "progressive-444.jpg", 9000, 9000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			svc, fileRepo := newSvcWithStorage(t, drive.NewLocalStorage(dir, "https://example.com/files"))

			_, err := svc.Upload(context.Background(), drive.UploadInput{
				User: &model.User{ID: "u1"}, Body: tc.body, Name: "big",
			})

			require.ErrorIs(t, err, drive.ErrImageExceedsDecodeBudget)
			assert.Empty(t, fileRepo.Files, "a refused upload must not leave a row")
			assert.Empty(t, storedFiles(t, dir), "a refused upload must not leave an object")
		})
	}
}

// What the budget does not cover is stored as before: an image inside the
// budget, a baseline JPEG of the same declared size as the refused progressive
// one, and data that merely cannot be decoded.
func TestUpload_AcceptsImagesInsideTheDecodeBudget(t *testing.T) {
	var small bytes.Buffer
	require.NoError(t, png.Encode(&small, image.NewNRGBA(image.Rect(0, 0, 8, 8))))
	cases := []struct {
		name string
		body []byte
	}{
		{"small image", small.Bytes()},
		{"exactly the pixel cap", pngDeclaring(t, 0x3FFF, 0x3FFF)},
		{"baseline JPEG of the size refused as progressive", jpegFixtureDeclaring(t, "baseline-444.jpg", 9000, 9000)},
		{"progressive JPEG inside the budget", jpegFixtureDeclaring(t, "progressive-444.jpg", 8000, 8000)},
		{"truncated JPEG", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fileRepo := newSvcWithStorage(t, drive.NewLocalStorage(t.TempDir(), "https://example.com/files"))

			_, err := svc.Upload(context.Background(), drive.UploadInput{
				User: &model.User{ID: "u1"}, Body: tc.body, Name: "ok",
			})

			require.NoError(t, err)
			assert.Len(t, fileRepo.Files, 1)
		})
	}
}

// fakeAVIF is an AVIF by its ftyp only: enough for the MIME detection, not
// decodable.
func fakeAVIF() []byte {
	return append([]byte{0, 0, 0, 0x1c, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f', 0, 0, 0, 0, 'a', 'v', 'i', 'f', 'm', 'i', 'f', '1', 'm', 'i', 'a', 'f'}, make([]byte, 64)...)
}

// holdTheOnlyMediaSlot makes svc have one media processing slot and keeps it
// taken until the returned func is called.
func holdTheOnlyMediaSlot(t *testing.T, svc *drive.Service, proc *slotHolderProcessor) (release func()) {
	t.Helper()
	svc.SetMediaProcessingConcurrency(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.GenerateAltsCtxForTest(context.Background(), proc.holder, "image/png")
	}()
	require.True(t, waitOrTimeout(proc.held), "the slot holder never started")
	var once sync.Once
	return func() {
		once.Do(func() {
			close(proc.release)
			<-done
		})
	}
}

// The header of an AVIF is read inside a media processing slot: its decoder
// copies the whole input even to read the dimensions, so the number of them
// running at once must stay bounded. Other formats do not wait for a slot
// (TestUpload_OriginalFailureStopsWaitingForMediaSlot).
func TestUpload_AVIFHeaderIsReadInsideAMediaSlot(t *testing.T) {
	avif := fakeAVIF()
	// AVIF のデコーダの初期化 (wasm のコンパイル) を、時間を測る区間の外で済ませる。
	// 最初の 1 回だけ秒の単位で掛かり、下の待ちの期限に当たりうる。
	_, _, _ = image.DecodeConfig(bytes.NewReader(avif))
	proc := &slotHolderProcessor{holder: []byte("slot-holder"), held: make(chan struct{}), release: make(chan struct{})}
	st := newProbeStorage(avif)
	originalWritten := make(chan struct{})
	var once sync.Once
	st.before = func(role string) error {
		if role == "original" {
			once.Do(func() { close(originalWritten) })
		}
		return nil
	}
	svc, _ := newParallelSvc(t, st, proc)
	release := holdTheOnlyMediaSlot(t, svc, proc)
	uploadDone := make(chan struct{})
	go func() {
		defer close(uploadDone)
		_, _ = svc.Upload(context.Background(), drive.UploadInput{User: &model.User{ID: "u1"}, Body: avif, Name: "a.avif"})
	}()
	defer func() {
		release()
		<-uploadDone
	}()

	// 枠が空くまで、ヘッダの判定の後ろにある原本の書き込みへ進まない。
	select {
	case <-originalWritten:
		t.Fatal("the original was written before the header was read inside a slot")
	case <-time.After(300 * time.Millisecond):
	}
	// 枠が空けば進む (手前で戻っていて書かれないだけ、ではないこと)。
	release()
	assert.True(t, waitOrTimeout(originalWritten), "the upload never went on after the slot was freed")
}

// watchedContext tells when its Err was first read. Err reports the state
// before the signal, so a cancel made after the signal cannot change it.
type watchedContext struct {
	context.Context
	once    sync.Once
	checked chan struct{}
}

func (c *watchedContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

// A request that goes away while its image waits for a slot still ends with a
// complete file: the alternates are made once the slot is free (#4553). A file
// kept without its webpublic would serve the original, metadata included.
func TestUpload_CancelledWhileWaitingForASlotKeepsTheAlternates(t *testing.T) {
	for name, body := range map[string][]byte{"a.png": parallelTestPNG(t), "a.avif": fakeAVIF()} {
		t.Run(name, func(t *testing.T) {
			proc := &slotHolderProcessor{holder: []byte("slot-holder"), held: make(chan struct{}), release: make(chan struct{})}
			svc, files := newParallelSvc(t, newProbeStorage(body), proc)
			release := holdTheOnlyMediaSlot(t, svc, proc)
			defer release()

			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &watchedContext{Context: parent, checked: make(chan struct{})}
			type result struct {
				file *model.DriveFile
				err  error
			}
			done := make(chan result, 1)
			go func() {
				f, err := svc.Upload(ctx, drive.UploadInput{User: &model.User{ID: "u1"}, Body: body, Name: name})
				done <- result{f, err}
			}()

			// Upload が入口の判定を越えてから切る。先に切ると「始めない」側になる。
			require.True(t, waitOrTimeout(ctx.checked), "Upload never looked at its context")
			cancel()
			select {
			case r := <-done:
				t.Fatalf("Upload returned while the slot was taken: file=%v err=%v", r.file, r.err)
			case <-time.After(100 * time.Millisecond):
			}
			release()

			select {
			case r := <-done:
				require.NoError(t, r.err)
				assert.NotNil(t, r.file.ThumbnailURL)
				assert.NotNil(t, r.file.WebpublicURL)
				assert.Len(t, files, 1)
			case <-time.After(30 * time.Second):
				t.Fatal("Upload never finished after the slot was freed")
			}
		})
	}
}
