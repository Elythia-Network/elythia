package drive

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/imagedecode"
	"github.com/elythia-network/elythia/internal/misc/jsstr"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/safehttp"
	"github.com/elythia-network/elythia/internal/safemath"
	"golang.org/x/sync/semaphore"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/core/role"
)

// Errors returned by Service.
var (
	// ErrFileNotFound is returned when the target file does not exist.
	ErrFileNotFound = errors.New("drive file not found")
	// ErrFolderNotFound is returned when the target folder does not exist.
	ErrFolderNotFound = errors.New("drive folder not found")
	// ErrParentFolderNotFound is returned when the parent folder referenced
	// by a create/update operation does not exist. Distinct from
	// ErrFolderNotFound so that drive/folders/update can map this to the
	// upstream NO_SUCH_PARENT_FOLDER code (#977).
	ErrParentFolderNotFound = errors.New("drive parent folder not found")
	// ErrAccessDenied is returned when a file/folder is owned by another user.
	ErrAccessDenied = errors.New("access denied")
	// ErrFolderNotEmpty is returned when attempting to delete a folder that
	// still has children.
	ErrFolderNotEmpty = errors.New("folder is not empty")
	// ErrUnallowedFileType is returned when an upload's MIME type is not
	// covered by the user's `uploadableFileTypes` role policy. Handler
	// translates this into upstream's UNALLOWED_FILE_TYPE error code
	// (UUID 4becd248-...) (#1028).
	ErrUnallowedFileType = errors.New("unallowed file type")
	// ErrCannotUnmarkSensitive is returned when a user with the
	// `alwaysMarkNsfw=true` role policy tries to clear `isSensitive` on
	// their own drive file. Handler translates this into the drive-specific
	// RESTRICTED_BY_ROLE response (UUID 7f59dccb-...) (#1028).
	ErrCannotUnmarkSensitive = errors.New("cannot unmark sensitive while alwaysMarkNsfw policy is active")
	// ErrMaxFileSizeExceeded is returned when the uploaded file size exceeds
	// the user's `maxFileSizeMb` role policy (#1029 PR-2). Handler maps this
	// to upstream's `MAX_FILE_SIZE_EXCEEDED` 400 response.
	ErrMaxFileSizeExceeded = errors.New("max file size exceeded")

	// ErrUndecodableImage is returned when an image cannot be decoded and
	// therefore cannot have its metadata stripped.
	//
	// **代替画像の生成は best-effort だが、この形だけは例外 (#3037 レビュー
	// 2 周目)。** webpublic が作られないと `GetPublicURL` が原本を指すので、
	// **EXIF の GPS がそのまま公開側へ出る** — この PR が別の経路で塞いだ穴と
	// 同じもの。しかも同じ理由で `NormalizeImageForDetection` も失敗するので、
	// センシティブ判定が fail-open で `false` を返す。作れないなら受け取らない。
	ErrUndecodableImage = errors.New("image cannot be decoded, so its metadata cannot be stripped")

	// ErrImageExceedsDecodeBudget is returned when the header of an uploaded
	// image declares more memory to decode it than the budget allows (#4551).
	//
	// **保存してから「代替画像なし」にしない。** サムネイルも webpublic も
	// 作れない画像は、EXIF (GPS を含む) の付いた原本がそのまま公開側と連合へ
	// 出る。予算を超えると宣言から分かるものは、受け取らない。本家は受け取る
	// (docs/divergence/security.md の「画像デコードの上限」)。
	ErrImageExceedsDecodeBudget = errors.New("image needs more memory to decode than the budget allows")
	// ErrUploadNotStarted is returned by Upload when its context had already
	// ended. It wraps the cause. Nothing was written.
	ErrUploadNotStarted = errors.New("upload not started")
	// ErrNoFreeSpace is returned when the user's current drive usage plus the
	// new file size exceeds `driveCapacityMb` (#1029 PR-2). Handler maps this
	// to upstream's `NO_FREE_SPACE` 400 response. remote user の場合 upstream
	// は `expireOldFile` で古い file を退去させて capacity を確保するが、
	// mk-go は remote user に本 gate を掛けずそのまま受け入れる。
	//
	// **これは未実装ではなく意図的**。mk-go はリモートメディアの実体を持たず
	// link 行 (`isLink=true` / `size=0`) しか作らないため、退去すべき実体が
	// 存在せず使用量にも乗らない。gate も LRU 退去も対象が無い
	// (docs/divergence/operations.md §5.5、#2411)。
	ErrNoFreeSpace = errors.New("no free space")
	// ErrInvalidFileName is returned when a file rename fails
	// ValidateFileName. Handler maps this to upstream's INVALID_FILE_NAME
	// (drive/files/update は 395e7156-..., create は f449b209-...) (#1564)。
	ErrInvalidFileName = errors.New("invalid file name")
	// ErrRecursiveNesting is returned when drive/folders/update would make a
	// folder its own ancestor (self-parent or ancestor cycle)。upstream
	// folders/update の recursiveNesting (#1564)。
	ErrRecursiveNesting = errors.New("recursive folder nesting")
)

// policyNumber は [role.PolicyNumber] の別名。呼び出し箇所が多いので短く
// 参照できるようにしてある。契約と理由はそちらの doc を参照。
func policyNumber(v any) (float64, bool) { return role.PolicyNumber(v) }

// policyMegabytesは数値policyを飽和byte数へ変換する。boolは値の存在ではなく、
// gateに使える正の上限であることを表す。0以下を「上限なし」と読むのは、
// Elythia独自の分割アップロードの保留容量 (chunkedUploadMaxPendingMb) だけに使う。
func policyMegabytes(v any) (int64, bool) {
	mb, ok := policyNumber(v)
	if !ok {
		return 0, false
	}
	return safemath.MulFloat64(mb, 1024*1024), mb > 0
}

// policyLimitBytes converts the upstream size policies (maxFileSizeMb,
// driveCapacityMb) to a byte limit. ok is false only when the policy is
// absent or not a number. 0 is a limit of 0 bytes and a negative value
// returns -1, which every size (including 0) exceeds.
//
// 本家 DriveService は `1024 * 1024 * policies.X` をそのまま比べるので、0 は
// 空でない本体を、負の値は 0 バイトの本体も拒む。上限なしになるのは policy が
// 無いときだけ。
func policyLimitBytes(v any) (int64, bool) {
	mb, ok := policyNumber(v)
	if !ok {
		return 0, false
	}
	if mb < 0 {
		return -1, true
	}
	if mb == 0 {
		return 0, true
	}
	return safemath.MulFloat64(mb, 1024*1024), true
}

// MaxUploadBytes reports the `maxFileSizeMb` role policy for a user, in bytes.
//
// **読み切る前に見るためのもの (#3037)。** `Upload` の中にも同じ判定がある
// が、あそこに届く時点で**本体はすでに全部メモリに載っている**。既定では
// policy が 30MB なのに `config.maxFileSize` が 250MB なので、
// 「30MB しか保存できない利用者が 250MB を送り付けてメモリを確保させる」
// ことができた。handler が先にこれを引いて、超える分は読まずに落とす。
//
// ok=false は「上限なし」(policy 未設定 / system file / role が未配線)。
// 判定できないときに勝手な上限を作らないための形で、`Upload` 側の
// `policyLimitBytes` の ok と同じ意味。0 は ok=true で 0、負の値は -1 を返す。
func (s *Service) MaxUploadBytes(user *model.User) (int64, bool) {
	// system file (user == nil) と remote user は `Upload` 側でも gate の
	// 対象外なので、ここでも上限を作らない。
	if user == nil || !user.IsLocal() || s.roleChecker == nil {
		return 0, false
	}
	policies := s.roleChecker.GetUserPolicies(user.ID)
	if policies == nil {
		return 0, false
	}
	return policyLimitBytes(policies["maxFileSizeMb"])
}

// CheckUploadType reports ErrUnallowedFileType when the user's role policies
// refuse files of the given MIME type. Upload applies the same rule.
//
// 時間のかかる処理でファイルを作る前に、作っても保存できないことを知るためのもの。
func (s *Service) CheckUploadType(user *model.User, mimeType string) error {
	if user == nil || s.roleChecker == nil || s.roleChecker.IsModerator(user.ID) {
		return nil
	}
	policies := s.roleChecker.GetUserPolicies(user.ID)
	if policies != nil && !mimeAllowedByPolicy(mimeType, policies["uploadableFileTypes"]) {
		return ErrUnallowedFileType
	}
	return nil
}

// ValidateFileName mirrors upstream DriveFileEntityService.validateFileName:
// the trimmed name must be non-empty, at most 200 characters, and must not
// contain a backslash, a slash, or "..".
//
// **長さと空白は JavaScript の数え方で見る (#3369)。** 本家は `name.length`
// (UTF-16 の code unit) と `name.trim()` で見るので、rune で数えると絵文字など
// サロゲートペアの文字を含む名前を本家より長く通し、strings.TrimSpace だと
// U+FEFF だけの名前を通して U+0085 だけの名前を落とす。ajv の maxLength
// (code point で数える) とは違う数え方なので、paramDef の検証を通った名前でも
// ここで落ちることがある (本家も同じ)。
//
// **NUL と不正な UTF-8 もここで落とす (#3037)。** `drive_file.name` は
// varchar なので、そのまま INSERT / UPDATE すると PostgreSQL が SQLSTATE 22021
// でクエリごと落とし、**認証済みの利用者が 1 文字で 500 を起こせる**。
// #3022 と同じく**既存の述語に畳んで既存の 400 に落とす** — 利用者にできること
// は変わらないので、wire に新しいエラーコードを足さない。
func ValidateFileName(name string) bool {
	return jsstr.HasNonSpace(name) &&
		colfit.Storable(name) &&
		jsstr.Len(name) <= 200 &&
		!strings.Contains(name, "\\") &&
		!strings.Contains(name, "/") &&
		!strings.Contains(name, "..")
}

// StreamingPublisher receives drive file life-cycle events so that
// WebSocket subscribers (the "drive" channel) can be pushed in real time.
// パッケージ間の循環依存を避けるためinterfaceで受け取る(実装はinternal/
// stream)。eventTypeは"fileCreated"/"fileUpdated"/"fileDeleted"。
// PublishDriveEvent body は upstream publishDriveStream に揃え、fileCreated /
// fileUpdated は packed DriveFileEntity (self)、fileDeleted は file id 文字列を
// 渡す (#2002)。型が event ごとに異なるため any で受ける。
type StreamingPublisher interface {
	PublishDriveEvent(userID, eventType string, body any)
}

// FolderStreamingPublisher receives drive folder life-cycle events for the
// "drive" WebSocket channel. upstream の publishDriveStream(userID,
// 'folderCreated'|'folderUpdated', folderObj) / ('folderDeleted', folder.id)
// に対応する (#1564)。body は packed folder (created/updated) または folder
// id 文字列 (deleted)。file 系イベントを扱う StreamingPublisher とは eventType
// 名前空間が別なので interface を分けている。実装は internal/stream。
type FolderStreamingPublisher interface {
	PublishDriveFolderEvent(userID, eventType string, body any)
}

// MainStreamPublisher emits real-time events to a single target user's `main`
// WebSocket channel. Used here to deliver `driveFileCreated` so the frontend
// can reflect uploads across screens (e.g. drop-upload UI).
// 循環依存を避けるためinterfaceで受け取る(実装はinternal/stream)。
type MainStreamPublisher interface {
	PublishMainEvent(userID, eventType string, body any)
}

// ChartHook is invoked after a drive file has been uploaded or deleted
// so the chart subsystem can record the byte / count delta. パッケージ
// 間の循環依存を避けるためinterfaceで受け取る(実装はcore/chart/
// charthook)。
type ChartHook interface {
	OnFileUploaded(file *model.DriveFile)
	OnFileDeleted(file *model.DriveFile)
}

// RoleChecker abstracts moderator-role + policy lookups so Show /
// Upload / Update can honour upstream Misskey's role-policy semantics
// without taking a hard dep on core/role (avoids circular imports).
//
// IsModerator is consumed by Show ("moderators can view any file") and
// Upload (moderators bypass uploadableFileTypes allowlist).
// GetUserPolicies is consumed by Upload (alwaysMarkNsfw / uploadableFileTypes)
// and Update (alwaysMarkNsfw guard against clearing isSensitive). nil
// policies map disables the gate (= test fixture). (#1028)
type RoleChecker interface {
	IsModerator(userID string) bool
	GetUserPolicies(userID string) map[string]any
}

// ModerationLogger records a moderator's action on another user's file.
// Satisfied by *core/moderationlog.Service.
type ModerationLogger interface {
	Log(ctx context.Context, moderatorID string, t moderationlog.LogType, info map[string]any)
}

// ModerationLogUserLookup resolves the owner of a file for the moderation
// log entry. Satisfied by repository.UserRepository.
type ModerationLogUserLookup interface {
	FindByID(id string) (*model.User, error)
}

// Service manages drive files and folders.
type Service struct {
	fileRepo            repository.DriveFileRepository
	folderRepo          repository.DriveFolderRepository
	storage             Storage
	idGen               id.Generator
	publisher           StreamingPublisher
	mainStreamPublisher MainStreamPublisher
	chartHook           ChartHook
	imageProcessor      ImageProcessor
	videoProcessor      VideoProcessor
	// Sensitive media detection
	sensitiveDetector SensitiveDetector
	sensitiveCfg      SensitiveConfig
	// officialSensitiveDetector は公式 sensitive-detector 契約 (2026.7.0) の
	// client。meta の API URL が設定されているとき優先される。
	officialSensitiveDetector *OfficialDetector
	// sensitiveSettingsProvider は meta を都度参照する live settings 源。
	sensitiveSettingsProvider func() SensitiveSettings
	// Optional moderator bypass for Show, and for the sensitive flag and
	// deletion of other users' files (#3678). Nil keeps the default
	// "owner-only" guard.
	roleChecker RoleChecker
	// modLog / modLogUsers は moderator が他人のファイルを操作したときの
	// モデレーションログ (#3678)。どちらかが nil ならログを残さない。
	modLog      ModerationLogger
	modLogUsers ModerationLogUserLookup
	// folderPublisher emits folderCreated/folderUpdated/folderDeleted to the
	// drive channel (#1564)。nil disables folder events.
	folderPublisher FolderStreamingPublisher
	// localStorage は storedInternal=true な行の実体があるローカル FS を常に
	// 指す backend。storage が object storage に切り替わっても、切替前に
	// 保存されたファイルはこちらにある (#1414 / #2315)。
	localStorage Storage
	// 分割アップロード (#2313)。両方が配線され、かつ storage が
	// MultipartStorage を満たすときだけ機能が有効になる。
	chunkedRepo     repository.ChunkedUploadSessionRepository
	chunkedSettings func() ChunkedUploadSettings
	// objectDeleteEnqueuer は object storage の実体削除を queue に逃がす
	// (#2325)。nil なら従来どおり同期削除にフォールバックする。
	objectDeleteEnqueuer ObjectDeleteEnqueuer
	// storageMigrationRunning reports whether the local-to-object-storage
	// migration (#4180) is running. nil means never.
	storageMigrationRunning func() bool
	// restoredCopies deletes the copies a file moved back to the local storage
	// left in object storage (#4197). nil means never.
	restoredCopies RestoredCopiesReleaser
	// mediaSlots は画像 / 動画処理の同時実行枠。**構築時に必ず埋める**
	// (`NewService`)。nil のまま使うと枠が無いのと同じになる。
	mediaSlots *semaphore.Weighted
	// mediaSlotCap は mediaSlots の容量。semaphore.Weighted は容量を公開
	// しないので、テストと自己検査のために持っておく。
	mediaSlotCap int
	// entityPacker は entity を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3796)。組み立てで渡す。
	entityPacker *entity.Packer
	// uploaderProfiles はアップロードした利用者のプロフィールの
	// alwaysMarkNsfw / autoSensitive を読む (#4057)。nil なら読まない。
	uploaderProfiles UploaderProfileLookup
}

// UploaderProfileLookup reads the uploader's profile for the drive settings
// that affect new files (alwaysMarkNsfw / autoSensitive).
type UploaderProfileLookup interface {
	FindProfileByUserID(userID string) (*model.UserProfile, error)
}

// SetUploaderProfiles wires the profile lookup used by Upload.
func (s *Service) SetUploaderProfiles(p UploaderProfileLookup) { s.uploaderProfiles = p }

// defaultMediaProcessingConcurrency is how many uploads may decode at once.
//
// **枠が無いと確保量を掛け算できた。** `processImage` は寸法 / blurhash /
// サムネイル / webpublic で**順に 4 回デコードしていた**ため、GC が前の 1 枚を
// 返す前に次を確保しえた (#3609 で 1 回にした)。認証済みの利用者が並行
// アップロードを投げるだけでそれを人数分重ねられた (`semaphore` / `Acquire(`
// の grep が 0 件だった)。
//
// **1 枠あたりの最悪値は 1GB 級 (#3037 レビュー 2 周目で実測)。**
// drive が渡すのは `imagedecode.MaxPixels` (64MP) ではなく
// `UpstreamMaxPixels` (0x3FFF^2 = 268MP) — upstream に揃える判断で、
// 厳しくすると 102MP の実写真をアップロードできなくなるため
// (`imagedecode.go` 参照)。16383x16383 の全画素ゼロ PNG は
// 数 MB 以下 (#3037 の計測では **764 KiB**。圧縮の設定で変わる) で作れて
// `UpstreamMaxPixels` にちょうど一致するので上限を通り抜ける。16383x16383 の入力 1 本の最大 RSS は、RGBA 8bit の全画素ゼロ
// PNG で、4 段がそれぞれデコードしていたころ **2.2〜3.0 GiB** (GC の時機で
// 揺れる。#3037 で 2.23 GiB、#3609 で 2.67〜2.99 GiB)、#3609 で 1 回にした後
// **1.09 GiB**。EXIF の向きを持つ JPEG は回転前と回転後の像を同時に持つので
// 後でも **1.40 GiB** (前は 2.35 GiB)。測り方は `docs/divergence/security.md`。
//
// **バイト予算はこの帯を縛らない。** 確保量の判定は
// `画素数 x 1 画素あたりのバイト数 > 上限画素数 x 4` なので、8bit 画像には
// 「宣言寸法の cap と同じ」判定にしかならない (16bit 画像を縛るための段)。
//
// **枠の本数はこの最悪値を前提にしていない。** 値と根拠は media proxy の枠
// (#3032) から採っており、あちらは 64MP の cap で測っている。2GB の VPS は
// `GOMAXPROCS / 2 = 1` なので、数 MB 以下のアップロード 1 本で RAM を使い
// 切りうる。`GOMEMLIMIT` の設定はリポジトリに無い (grep 0 件)。**残存リスクとして
// `docs/divergence.md` に記録してある。**
//
// **値と根拠は media proxy の枠 (#3032) と同じ。** 同じデコーダで同じ中間
// バッファを確保するので、あちらの実測 (8 core / AVIF / c=8 で peak RSS が
// 枠 1 → 131MB、2 → 409MB、4 → 636MB、8 → 995MB、無制限 → 959MB) がそのまま
// 当てはまる。GOMAXPROCS 全部にすると無制限と区別が付かず枠を持つ意味が無い。
// 詳細は `internal/core/mediaproxy/cpulimit.go`。
func defaultMediaProcessingConcurrency() int {
	if n := runtime.GOMAXPROCS(0) / 2; n > 0 {
		return n
	}
	return 1
}

// ObjectDeleteEnqueuer queues the removal of one object storage object.
// Implemented by queue.Client (EnqueueDeleteObjectStorageFile).
type ObjectDeleteEnqueuer interface {
	EnqueueDeleteObjectStorageFile(key string) error
}

// RestoredCopiesReleaser deletes the copies drive files moved back to the
// local storage left in object storage, reading the copies of all the files
// at once (#4267). StorageMigrator implements it.
type RestoredCopiesReleaser interface {
	ReleaseRestoredCopiesOfFiles(ctx context.Context, fileIDs []string)
}

// RestorableFileIDs returns the ids of the files among files that may have
// left copies in object storage by being moved back to the local storage.
func RestorableFileIDs(files []*model.DriveFile) []string {
	var ids []string
	for _, f := range files {
		if f.StoredInternal && !f.IsLink {
			ids = append(ids, f.ID)
		}
	}
	return ids
}

// SetRestoredCopyReleaser attaches what deletes the copies a deleted file
// left in object storage when it was moved back (#4197).
//
// 名前は単数のままにしている。組み立て (router.go) とその配線の検査が、この名前で
// 他の SetRestoredCopyReleaser と並べて呼んでいる。受け取る型はバッチ版 (#4267)。
func (s *Service) SetRestoredCopyReleaser(r RestoredCopiesReleaser) {
	s.restoredCopies = r
}

// SetObjectDeleteEnqueuer attaches the queue client used to delete object
// storage objects asynchronously. Optional — nil keeps inline deletion.
func (s *Service) SetObjectDeleteEnqueuer(e ObjectDeleteEnqueuer) {
	s.objectDeleteEnqueuer = e
}

// deleteFileObjects removes a row's primary / thumbnail / webpublic objects.
//
// upstream `DriveService.deleteFile` と同じ振り分け: ローカル FS
// (storedInternal=true) は同期削除、object storage 上の実体は queue に積む。
// 実体を持たない link 行は何もしない。
//
// 戻り値は primary object の削除結果だけ。サムネイル / webpublic の失敗で
// 行の削除を止めると、消せない実体のせいで行が永久に残ってしまう。
func (s *Service) deleteFileObjects(f *model.DriveFile) error {
	if !hasStoredObjects(f) {
		return nil
	}
	primaryErr := s.deleteStoredObjects(f)
	// 本体を消せなかったときは行が残るので、写しも残す (消すと、移す処理がこの後で
	// 写した行が実体を失いうる)。
	if primaryErr == nil {
		s.deleteMigrationCopies(f)
	}
	return primaryErr
}

// hasStoredObjects reports whether f has objects deleting it deletes.
//
// upstream の分岐順 (`if storedInternal ... else if !isLink`) に合わせる。
// link 行は実体を持たないので何もしない。storedInternal が立っている行は
// link フラグに関わらずローカル FS を消す。
func hasStoredObjects(f *model.DriveFile) bool {
	return f != nil && (f.StoredInternal || !f.IsLink)
}

// deleteStoredObjects deletes the primary / thumbnail / webpublic objects of
// f, which hasStoredObjects reports true for, and returns the result of the
// primary object. It leaves the copies of the migration alone.
func (s *Service) deleteStoredObjects(f *model.DriveFile) error {
	del := s.objectDeleter(f)
	var primaryErr error
	if f.AccessKey != nil && *f.AccessKey != "" {
		primaryErr = del(*f.AccessKey)
	}
	for _, key := range []*string{f.ThumbnailAccessKey, f.WebpublicAccessKey} {
		if key != nil && *key != "" {
			_ = del(*key)
		}
	}
	return primaryErr
}

// DeleteFilesObjects removes the stored objects of each of files (the
// primary, thumbnail and webpublic objects, the local copy the migration to
// object storage left, and the copies left in object storage by moving a
// file back) the way deleting the file from the drive does, without deleting
// the rows. The caller deletes the rows whatever the result. It returns the
// error of the primary object of each file at the same index (#4267). It
// reads the copies left by moving the files back at once, and asks whether
// the migration is running at most once.
//
// アカウントの削除 (delete-account のジョブ) が、行をまとめて消す前に呼ぶ。行だけを
// 消すと、実体がローカルにもオブジェクトストレージにも残り、public-read のバケットでは
// 公開 URL から取れ続ける (本家の DeleteAccountProcessorService は deleteFileSync で消す)。
//
// **本体を消せなくても写しは消す** (DeleteAllByHost と同じ)。呼ぶ側は必ず行を消すので、
// deleteFileObjects のように写しを残すと、誰も指さない写しになる。
//
// アカウントの削除は 100 件ずつ消す。1 件ずつ消すと、戻した写しの表と移す処理の lock
// (Redis) をファイルの数だけ引く (#4267 より前の DeleteFileObjects)。消す実体と順序
// (ファイルごとに本体を消してから写しを消す) は 1 件ずつのときと同じ。
func (s *Service) DeleteFilesObjects(files []*model.DriveFile) []error {
	errs := make([]error, len(files))
	withObjects := make([]*model.DriveFile, 0, len(files))
	for i, f := range files {
		if !hasStoredObjects(f) {
			continue
		}
		errs[i] = s.deleteStoredObjects(f)
		withObjects = append(withObjects, f)
	}
	s.deleteMigrationCopiesOf(withObjects)
	return errs
}

// HasMigratedLocalCopy reports whether f was copied to object storage by the
// local-to-object-storage migration (#4180), which leaves the local copy in
// place until the purge (#4182) deletes it. Deleting such a file must delete
// the local copy too, or nothing points at it any more.
func HasMigratedLocalCopy(f *model.DriveFile) bool {
	return f != nil && !f.StoredInternal && !f.IsLink && f.ObjectStorageMigratedAt != nil
}

// deleteMigrationCopies removes the copies the local-to-object-storage
// migration (#4180) leaves on the other storage. Best effort.
//
//   - 移したファイル (objectStorageMigratedAt がある) は、ローカルを消す処理 (#4182)
//     を流すまでローカルに写しが残る。行を消すとローカルの写しは誰も指さなくなり、
//     消す処理の対象にも入らないので、ここで消す (消した後なら、無いファイルを消すだけ)
//   - ローカルの行でも、移す処理が並行して写し終えていれば、オブジェクトストレージに
//     写しがある (この削除が行を読んだ後に、移す処理が印を付けた場合)。どの記録にも
//     残らない孤児になるので、移す処理の実行中は消すジョブを積む。無いキーを消しても
//     失敗にはならない。実行中でなければ積まない (本家と同じく、ローカルの行の削除で
//     オブジェクトストレージには触れない)。積んだジョブが写しの Put より先に動き、その
//     後で印が付いてから行が消えると写しが残る (数ミリ秒の窓で、塞がない。アカウントの
//     削除は 100 件を読んでから行を消すので、窓はそのバッチを処理する時間に広がる)
func (s *Service) deleteMigrationCopies(f *model.DriveFile) {
	s.deleteMigrationCopiesOf([]*model.DriveFile{f})
}

// deleteMigrationCopiesOf does what deleteMigrationCopies does for each of
// files, reading the restored copies at once and asking whether the
// migration is running at most once (#4267). The caller has deleted the
// primary objects of files.
//
// 実行中かは、本体を消し終えた (消そうとした) 直後、戻した写しを消すより前に 1 回だけ
// 読む。読んだ後で移す処理が始まっても、消せた本体はもう無いので写せない。本体を消せ
// なかった行は、読んだ後で始まった移す処理に写されうる (1 件ずつ消していたときと同じ)。
// 効くのは「終わる」方向で、移す処理がファイル X を写して印を付け、そのまま実行を終えて
// lock を返すと、読んだ時点で終わっていれば積まずに写しが孤児になる。1 件ずつ消して
// いたときは、X の本体を消し、X の戻した写しを消して (写しの無いファイルでは一覧を
// 1 本引いて) から読んでいた。今は X の本体を消してから、バッチで X より後のファイルの
// 本体を消して読む。
//   - 戻した写しのある X では、写しをバケットから消す時間 (最大 30 秒) を含まなくなる
//     ので、窓は狭くなる
//   - 写しの無い X では、一覧の 1 本 (百数十 µs) の代わりに後ろのファイルの本体を消す
//     時間が入るので、窓は広がる。普段はローカルの削除かジョブを積むだけだが、積めない
//     ときはその場でバケットから消す (objectDeleter) ので、その往復も入る
func (s *Service) deleteMigrationCopiesOf(files []*model.DriveFile) {
	if len(files) == 0 {
		return
	}
	running := s.mayQueueMigrationCopies() &&
		slices.ContainsFunc(files, func(f *model.DriveFile) bool { return f.StoredInternal }) &&
		s.storageMigrationRunning()
	// ローカルへ戻したファイル (#4183) の写しはバケットに残っている。どの写しかは記録に
	// あるので、記録のある行だけ消す (#4197)。管理画面の掃除と違い、行を消す前に消す。
	// 行の削除が失敗するのは DB の障害のときだけなので、消そうとしたファイルの写しが先に
	// 無くなるだけになる (アカウントの削除は、ジョブの再試行で同じ行を消し直す)。
	if s.restoredCopies != nil {
		if ids := RestorableFileIDs(files); len(ids) > 0 {
			s.restoredCopies.ReleaseRestoredCopiesOfFiles(context.Background(), ids)
		}
	}
	for _, f := range files {
		s.deleteOtherStorageCopies(f, running)
	}
}

// mayQueueMigrationCopies reports whether deleting a local row may queue the
// deletion of a copy the migration made: object storage is the storage and
// the queue and the probe of the migration are wired.
func (s *Service) mayQueueMigrationCopies() bool {
	return s.objectDeleteEnqueuer != nil && s.storageMigrationRunning != nil && !StorageIsLocal(s.storage)
}

// deleteOtherStorageCopies removes the copy the migration left of f on the
// storage f is not served from. migrationRunning is whether the migration was
// running after the primary objects were deleted, or after deleting them
// failed (DeleteAllByHost and DeleteFilesObjects release the copies of a file
// whose primary object could not be deleted too).
func (s *Service) deleteOtherStorageCopies(f *model.DriveFile, migrationRunning bool) {
	keys := []*string{f.AccessKey, f.ThumbnailAccessKey, f.WebpublicAccessKey}
	switch {
	case HasMigratedLocalCopy(f) && s.localStorage != nil:
		for _, key := range keys {
			if key != nil && *key != "" {
				if err := s.localStorage.Delete(*key); err != nil {
					slog.Warn("drive: delete the local copy of a migrated file", "fileId", f.ID, "err", err)
				}
			}
		}
	case f.StoredInternal && migrationRunning && s.mayQueueMigrationCopies():
		for _, key := range keys {
			if key != nil && *key != "" {
				if err := s.objectDeleteEnqueuer.EnqueueDeleteObjectStorageFile(*key); err != nil {
					slog.Warn("drive: enqueue the delete of a possible migration copy", "fileId", f.ID, "err", err)
				}
			}
		}
	}
}

// objectDeleter picks the deletion strategy for f.
//
// enqueue に失敗したときは同期削除へ倒す。queue が死んでいるからといって実体を
// 取りこぼすと、追跡する手掛かりが無いまま課金され続ける孤児になる。
func (s *Service) objectDeleter(f *model.DriveFile) func(string) error {
	if !f.StoredInternal && s.objectDeleteEnqueuer != nil {
		return func(key string) error {
			err := s.objectDeleteEnqueuer.EnqueueDeleteObjectStorageFile(key)
			if err == nil {
				return nil
			}
			slog.Warn("drive: enqueue object delete failed, deleting inline", "fileId", f.ID, "err", err)
			return s.storageFor(f).Delete(key)
		}
	}
	return s.storageFor(f).Delete
}

// SetStorageMigrationRunning wires the probe deleteMigrationCopies uses to
// tell whether the local-to-object-storage migration is running (#4180).
func (s *Service) SetStorageMigrationRunning(running func() bool) {
	s.storageMigrationRunning = running
}

// SetFolderStreamingPublisher attaches the drive-channel publisher for folder
// life-cycle events (#1564)。Optional — nil disables emit.
func (s *Service) SetFolderStreamingPublisher(p FolderStreamingPublisher) {
	s.folderPublisher = p
}

// publishFolderEvent is the best-effort wrapper for folder events.
func (s *Service) publishFolderEvent(userID, eventType string, body any) {
	if s.folderPublisher == nil || userID == "" {
		return
	}
	s.folderPublisher.PublishDriveFolderEvent(userID, eventType, body)
}

// SetLocalStorage wires the always-local backend used to reach rows whose
// `storedInternal` is true while object storage is the active backend (#1414 /
// #2315). Optional: when unset those rows fall back to the primary storage,
// which is correct only while object storage is disabled.
func (s *Service) SetLocalStorage(st Storage) { s.localStorage = st }

// storageFor picks the backend that holds f, mirroring upstream
// `DriveService.deleteFile` which branches on `file.storedInternal`.
//
// オブジェクトストレージを有効にする前に保存されたファイルはローカル FS に
// 残る。primary だけを見て消すと、S3 に存在しないキーを消しに行って空振りし、
// ローカルに孤児が残り続ける。
func (s *Service) storageFor(f *model.DriveFile) Storage {
	if f != nil && f.StoredInternal && s.localStorage != nil {
		return s.localStorage
	}
	return ResolveStorage(s.storage)
}

// ReadFileBody reads the stored bytes of f from whichever backend actually
// holds it (#2966).
//
// **HTTP で自分の公開 URL を叩かない。** SSRF ガードと衝突するうえ、非公開
// URL や内部向けの構成では取れず、DB 上の行と実体の対応も確かめられない。
// `storageFor` は `storedInternal` を見るので、オブジェクトストレージへ
// 移行する前に保存されたファイルもローカルから読める。
//
// max を超える本体は読まずにエラーにする (絵文字として複製する用途で、
// 上限なしにすると 1 リクエストで任意サイズをメモリに載せられる)。
func (s *Service) ReadFileBody(f *model.DriveFile, max int64) ([]byte, error) {
	if f == nil {
		return nil, ErrObjectNotFound
	}
	// **リンクは実体を持たない。** `isLink` の行は URL を指しているだけなので、
	// storage から読めない (#2966 の複製はこの経路を使わない前提だが、
	// 呼び出し側が増えたときに黙って空を返さないようにする)。
	if f.IsLink {
		return nil, ErrObjectNotFound
	}
	if f.AccessKey == nil || *f.AccessKey == "" {
		return nil, ErrObjectNotFound
	}
	st := s.storageFor(f)
	if st == nil {
		return nil, ErrObjectNotFound
	}
	rc, err := st.Get(*f.AccessKey)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return safehttp.ReadAllLimit(rc, max)
}

// CopyToSystemFile duplicates src as a system-owned drive file (userId /
// userHost NULL) and returns the copy (#2966).
//
// 元のファイルは読むだけで、移動も変更も削除もしない。所有権を移すと、ノートの
// 添付やプロフィールで使っているファイルが利用者の drive から突然消える。
//
// **実体はストレージから直に読む。** 自分の公開 URL を HTTP で叩くと SSRF ガードと
// 衝突し、非公開 URL の構成では取れず、DB 上の行と実体の対応も確かめられない。
// `ReadFileBody` の `storageFor` が `storedInternal` を見るので、オブジェクト
// ストレージへ移行する前に保存されたファイルもローカルから読める。
//
// max は読み出しの上限。**ここには既定値を置かない** — 用途ごとの上限を呼び出し側が
// 1 箇所で定義できるようにするため (絵文字は core/emojiapplication の
// MaxEmojiCopyBytes が唯一の定義で、申請側と承認側で食い違うと「申請はできたのに
// 承認だけが恒久的に失敗する」サイズ帯が生まれる)。
//
// 実体が無い行 (isLink / accessKey 無し / ストレージから消えた) は
// ErrObjectNotFound、上限超過は safehttp.ErrResponseTooLarge が `%w` で伝わるので、
// 呼び出し側は errors.Is で種別を分けられる。
func (s *Service) CopyToSystemFile(ctx context.Context, src *model.DriveFile, name string, sensitive bool, max int64) (*model.DriveFile, error) {
	if src == nil {
		return nil, fmt.Errorf("no source file")
	}
	body, err := s.ReadFileBody(src, max)
	if err != nil {
		return nil, fmt.Errorf("read source file: %w", err)
	}

	driveName := name
	if driveName == "" {
		driveName = src.Name
	}
	// **`User: nil` が system-owned の作り方。** 利用者に紐付けると、ロールの
	// 変更やアカウント削除で巻き込まれる。`Force` は user==nil のとき dedup が
	// 元から効かないので no-op だが、「重複しても新しいファイルを作る」契約を
	// 読み手に示すために明示する。
	df, err := s.Upload(ctx, UploadInput{
		User:  nil,
		Body:  body,
		Name:  driveName,
		Force: true,
		// **センシティブの指定は引き継ぐ。** 元ファイルに印が無くても、呼び出し側
		// (申請) が sensitive を指定していれば複製にも付ける。
		IsSensitive: src.IsSensitive || sensitive,
	})
	if err != nil {
		return nil, fmt.Errorf("upload copy to drive: %w", err)
	}
	return df, nil
}

// IsSystemOwned reports whether f belongs to the instance itself rather than to
// a local user or to a remote author.
//
// **条件は孤児 cleanup の guard (`orphanWhere`) と同じ。** あちらが
// `"userId" IS NULL AND "userHost" IS NULL` を system 所有の定義にしているので、
// ここで片方だけを見ると「cleanup からは守られないのに複製も要らない」と判定する
// 行が生まれる。リモート由来の行 (`userHost` 非 NULL) は
// `admin/drive/clean-remote-files` で消えるので system 所有ではない。
func IsSystemOwned(f *model.DriveFile) bool {
	return f != nil && f.UserID == nil && f.UserHost == nil
}

// PreferWebpublicURL returns f's webpublic URL when present, else its canonical
// URL (upstream `webpublicUrl ?? url`).
//
// **絵文字の `originalUrl` にはこれを使わない。** drive の孤児 cleanup は
// `emoji.originalUrl = drive_file.url` または `publicUrl = url` を参照保護の条件に
// しているので、`originalUrl` に webpublic だけを入れると保護が外れて消される。
func PreferWebpublicURL(f *model.DriveFile) string {
	if f == nil {
		return ""
	}
	if f.WebpublicURL != nil && *f.WebpublicURL != "" {
		return *f.WebpublicURL
	}
	return f.URL
}

// PreferWebpublicType returns f's webpublic MIME when present, else its
// canonical type (upstream `webpublicType ?? type`). Returned as a pointer so a
// non-empty value lands in emoji.type and NULL when both are empty.
func PreferWebpublicType(f *model.DriveFile) *string {
	if f == nil {
		return nil
	}
	if f.WebpublicType != nil && *f.WebpublicType != "" {
		t := *f.WebpublicType
		return &t
	}
	if f.Type != "" {
		t := f.Type
		return &t
	}
	return nil
}

// SetSensitiveDetection attaches the sensitive media detector and config.
func (s *Service) SetSensitiveDetection(detector SensitiveDetector, cfg SensitiveConfig) {
	s.sensitiveDetector = detector
	s.sensitiveCfg = cfg
}

// SensitiveSettings bundles the meta-driven sensitive detection state used
// per upload. Config は従来の検出モード/感度、Official は 2026.7.0 の公式
// sensitive-detector 接続設定。
type SensitiveSettings struct {
	Config   SensitiveConfig
	Official OfficialDetectorSettings
}

// SetSensitiveSettingsProvider wires a live meta source for sensitive
// detection settings. upstream TS は meta を都度参照するため、admin の設定
// 変更が再起動なしで反映される。provider が nil の場合は
// SetSensitiveDetection の起動時 snapshot (旧挙動) を使う。
func (s *Service) SetSensitiveSettingsProvider(p func() SensitiveSettings) {
	s.sensitiveSettingsProvider = p
}

// SetOfficialSensitiveDetector attaches the official sensitive-detector
// client (upstream 2026.7.0 protocol)。meta.sensitiveMediaDetectionApiUrl が
// 設定されているとき legacy detector より優先される。
func (s *Service) SetOfficialSensitiveDetector(d *OfficialDetector) {
	s.officialSensitiveDetector = d
}

// NewService constructs a DriveService.
//
// entityPacker packs the files published to the drive and main streams
// (#3796). roleChecker supplies the role policies (MIME allowlist, forced
// NSFW, file size and capacity limits) and the moderator check that lets
// moderators inspect any file, matching upstream drive/files/show; nil keeps
// the owner-only check and no policy limits. modLog and modLogUsers write the
// moderation log when a moderator changes the sensitive flag of, or deletes,
// another user's file (#3678); modLogUsers resolves the owner's username and
// host. A nil logger skips the entry.
//
// どれも無いと黙って劣化する (ファイルの url などを media proxy を通さずに返す /
// 1 つの nil で MIME 許可リスト・NSFW 強制・ファイルサイズ上限・容量上限が同時に
// 外れる / モデレーターが他人のファイルを変えても消してもログに残らない) ので、
// 構築子の必須の引数で受ける (#3825)。
func NewService(
	fileRepo repository.DriveFileRepository,
	folderRepo repository.DriveFolderRepository,
	storage Storage,
	idGen id.Generator,
	entityPacker *entity.Packer,
	roleChecker RoleChecker,
	modLog ModerationLogger,
	modLogUsers ModerationLogUserLookup,
) *Service {
	return &Service{
		fileRepo:     fileRepo,
		folderRepo:   folderRepo,
		storage:      storage,
		idGen:        idGen,
		entityPacker: entityPacker,
		roleChecker:  roleChecker,
		modLog:       modLog,
		modLogUsers:  modLogUsers,
		mediaSlots:   semaphore.NewWeighted(int64(defaultMediaProcessingConcurrency())),
		mediaSlotCap: defaultMediaProcessingConcurrency(),
	}
}

// SetMediaProcessingConcurrency resizes the image/video processing pool.
//
// n <= 0 は既定に戻す。**枠を無くす指定は用意しない** — 無制限にすると、
// 認証済みの利用者が並行アップロードだけでプロセスを落とせる状態に戻る。
//
// **起動時専用。goroutine-safe ではない。** `mediaproxy.SetCPUConcurrency` と
// 同じ理由で、リクエストを捌いている最中に呼ぶと (a) `acquireMediaSlot` の
// 読みとの間でデータ競合になり、(b) 旧枠の保持者と新枠の容量で一瞬 2n 本が
// 同時にデコードする = **この枠が守っている不変条件そのものが破れる**。
func (s *Service) SetMediaProcessingConcurrency(n int) {
	if n <= 0 {
		n = defaultMediaProcessingConcurrency()
	}
	s.mediaSlotCap = n
	s.mediaSlots = semaphore.NewWeighted(int64(n))
}

// SetStreamingPublisher attaches a StreamingPublisher invoked best-effort
// after Upload / Update / Delete succeed.
func (s *Service) SetStreamingPublisher(p StreamingPublisher) {
	s.publisher = p
}

// SetMainStreamPublisher attaches a publisher used to emit `driveFileCreated`
// on the uploader's main channel. Optional — nil disables main-stream emit
// but the drive-channel `fileCreated` event remains unaffected.
func (s *Service) SetMainStreamPublisher(p MainStreamPublisher) {
	s.mainStreamPublisher = p
}

// SetChartHook attaches a ChartHook invoked best-effort after a drive
// file has been uploaded or deleted.
func (s *Service) SetChartHook(h ChartHook) {
	s.chartHook = h
}

// SetImageProcessor attaches an ImageProcessor for thumbnail/webpublic
// generation during upload.
func (s *Service) SetImageProcessor(p ImageProcessor) {
	s.imageProcessor = p
}

// SetVideoProcessor attaches a VideoProcessor for video thumbnail
// extraction during upload.
func (s *Service) SetVideoProcessor(p VideoProcessor) {
	s.videoProcessor = p
}

// publishEvent is a tiny best-effort wrapper around publisher.PublishDriveEvent.
func (s *Service) publishEvent(userID, eventType string, body any) {
	if s.publisher == nil || userID == "" {
		return
	}
	s.publisher.PublishDriveEvent(userID, eventType, body)
}

// UploadInput is the parameter set for Service.Upload.
type UploadInput struct {
	User        *model.User
	Body        []byte
	Name        string
	Comment     *string
	FolderID    *string
	IsSensitive bool
	Force       bool // if true, do not deduplicate by md5 hash
	// RequestIP / RequestHeaders はモデレーション目的で drive_file 行に
	// 記録される (upstream DriveService と同じく admin/drive/show-file の
	// IP タブから参照される、#1148)。handler 層が c.RealIP() / c.Request().
	// Header から構築して渡す。system file (User==nil) や upload-from-url
	// の経路では空のままで OK (= row column は nil / "{}" のまま)。
	RequestIP      *string
	RequestHeaders datatypes.JSON
	// PreStored marks the body as already present in storage, so Upload skips
	// its own Put and adopts the given key/URL for the main object. Set by the
	// chunked upload path (#2313), where the object was assembled by the
	// storage backend's multipart API.
	//
	// 呼び出し側の責務: dedup で既存 file が返ったときや Upload がエラーを
	// 返したときは、pre-stored object を消すこと。Upload は自分で Put して
	// いない object の後始末を、fileRepo.Create 失敗の rollback 以外では
	// 行わない。
	PreStored *PreStoredObject
}

// PreStoredObject identifies an object that already exists in storage.
type PreStoredObject struct {
	AccessKey string
	URL       string
}

// Upload writes a file to storage and creates a drive_file row. もし同じmd5の
// ファイルが既に存在し Force=false なら、既存レコードを返す (deduplication)。
//
// in.User == nil は「system 所有 drive file」を表現する (Misskey TS の
// driveService.uploadFromUrl({user: null, ...}) と等価)。system file は
// 特定 user に紐付かないため md5 dedup / folder 所有権チェック / sensitive
// 検出 / stream publish はいずれも skip する。custom emoji のリモート→
// local コピー (#670) など、誰のものでもないがインスタンスが管理する
// アセット用。
//
// ctx only decides whether the upload starts. Once started, it runs to the end
// even if ctx is cancelled (#4553).
//
// **途中で打ち切らないのは、打ち切ると劣化したファイルが確定するため。** 代替画像の
// 生成とセンシティブの判定は best-effort で、ctx が切れると黙って飛ぶ。webpublic の
// 無いファイルは EXIF の付いた原本が公開側へ出る。外へ出る処理 (detector・ffmpeg) は
// それぞれ期限を持つので、切り離しても居座らない。ストレージの書き込みは、もとから
// ctx を見ない。
func (s *Service) Upload(ctx context.Context, in UploadInput) (*model.DriveFile, error) {
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %w", ErrUploadNotStarted, context.Cause(ctx))
	}
	ctx = context.WithoutCancel(ctx)

	// in.Body は []byte なので bytes.Reader 経由のAnalyseFileは失敗しない。
	// AnalyseFile自体は io.Reader を取るがエラー経路はここでは到達しない。
	info, _ := AnalyseFile(bytes.NewReader(in.Body))

	// role policy gate (#1028)。system file (in.User == nil) は policy 対象外。
	// upstream Misskey TS DriveService と同様、moderator は uploadableFileTypes
	// allowlist を bypass し、それ以外の user は allowlist match を要求する。
	// alwaysMarkNsfw policy が true なら IsSensitive を強制 true にし、
	// sensitive detection は実行しても無意味なので skip フラグを立てる。
	var rolePolicyForceSensitive bool
	if in.User != nil && s.roleChecker != nil {
		isModerator := s.roleChecker.IsModerator(in.User.ID)
		policies := s.roleChecker.GetUserPolicies(in.User.ID)
		if !isModerator && policies != nil {
			if !mimeAllowedByPolicy(info.MimeType, policies["uploadableFileTypes"]) {
				return nil, ErrUnallowedFileType
			}
		}
		if policies != nil {
			if v, ok := policies["alwaysMarkNsfw"].(bool); ok && v {
				rolePolicyForceSensitive = true
				in.IsSensitive = true
			}
		}
		// maxFileSizeMb / driveCapacityMb gate (#1029 PR-2)。upstream Misskey TS
		// `DriveService.addFile` は **local user のみ** local capacity / size を
		// 強制し、remote user は expireOldFile で逃げ道を作る。mk-go も remote は
		// skip するが、理由が違う: リモートメディアの実体を持たない設計なので
		// gate すべき容量そのものが発生しない (link 行は `size=0`)。expireOldFile
		// 相当を足さないのも同じ理由で、意図的な差分 (docs/divergence/operations.md §5.5)。
		if in.User.IsLocal() && policies != nil {
			if maxBytes, ok := policyLimitBytes(policies["maxFileSizeMb"]); ok {
				if int64(len(info.Body)) > maxBytes {
					return nil, ErrMaxFileSizeExceeded
				}
			}
			if capacityBytes, ok := policyLimitBytes(policies["driveCapacityMb"]); ok {
				// UsageByUser の DB error を握り潰すと usage=0 として gate を
				// pass してしまい driveCapacityMb 制限が事実上効かなくなる。
				// production の transient DB error 時に黙って upload を許可する
				// のは避けたいので明示的に internal error として伝播する。
				usage, err := s.fileRepo.UsageByUser(in.User.ID)
				if err != nil {
					return nil, fmt.Errorf("calc drive usage: %w", err)
				}
				if safemath.SumExceedsInt64(capacityBytes, usage, int64(len(info.Body))) {
					return nil, ErrNoFreeSpace
				}
			}
		}
	}

	// 宛先 folder の所有権チェック (system file は folder を持たない前提なので skip)。
	// 他人所有 folder も「不在」として ErrFolderNotFound に統一する: missing と
	// others' で response が変わると folder 存在 oracle になる。upstream addFile は
	// 両者とも NO_SUCH_FOLDER で区別しない (2026.11.1 の #18151 までは 500)。
	//
	// **同じ中身のファイルを返す分岐 (FindByMD5) より前に置く (本家 2026.11.1、#18151)。**
	// 後ろにあると、force=false で消えたフォルダを指定したときに既存のファイルが返り、
	// 既定のアップロード先のフォルダを消した利用者が、失敗に気付かないまま別の場所の
	// ファイルを受け取る。
	if in.User != nil && in.FolderID != nil {
		folder, err := s.folderRepo.FindByID(*in.FolderID)
		if err != nil {
			// **DB 障害を not-found に丸めない** (#2799)。
			if !repository.IsNotFound(err) {
				return nil, err
			}
			return nil, ErrFolderNotFound
		}
		if folder.UserID == nil || *folder.UserID != in.User.ID {
			return nil, ErrFolderNotFound
		}
	}

	if in.User != nil && !in.Force {
		existing, err := s.fileRepo.FindByMD5(in.User.ID, info.MD5)
		if err == nil {
			return existing, nil
		}
		if !repository.IsNotFound(err) {
			// **DBの障害を「同じ中身のファイルが無い」に丸めない** (#4577)。丸めると、
			// 同じファイルを二重に保存する。
			return nil, fmt.Errorf("find a file with the same content: %w", err)
		}
	}

	// プロフィールの「常にセンシティブにする」と「自動でセンシティブにする」(#4057)。
	// 本家 `DriveService.addFile` と同じく、前者はローカルの利用者だけに効く。
	// 後者はサーバーの判定の結果を採るかどうかなので、管理者が
	// setSensitiveFlagAutomatically を切っていても判定を走らせる。本家と同じく
	// 同じ中身のファイルを返す分岐 (FindByMD5) の後で読む。
	profileAutoSensitive := false
	if in.User != nil && in.User.IsLocal() && s.uploaderProfiles != nil {
		profile, err := s.uploaderProfiles.FindProfileByUserID(in.User.ID)
		switch {
		case err == nil:
			if profile != nil {
				in.IsSensitive = in.IsSensitive || profile.AlwaysMarkNsfw
				profileAutoSensitive = profile.AutoSensitive
			}
		case repository.IsNotFound(err):
			// プロフィールの行が無い利用者は、設定を入れていないのと同じに扱う。
		default:
			// **DB 障害で設定を飛ばさない。** 続けると「常にセンシティブにする」を入れた
			// 利用者のファイルが、センシティブなしで公開される。
			return nil, fmt.Errorf("load uploader profile: %w", err)
		}
	}

	// backend は meta から動的に解決される (#2315)。本体・サムネイル・
	// webpublic の書き込みと storedInternal の決定が途中の設定変更で
	// ちぐはぐにならないよう、ここで一度だけ固定する。
	//
	// PreStored (#2313) の場合も同じ backend を使う。分割アップロードは
	// MultipartStorage を要求するので backend は必ず object storage 側であり、
	// storedInternal は false になる。
	// **メタデータを落とせない画像は受け取らない (#3037 レビュー 2 周目)。**
	//
	// 代替画像の生成は best-effort だが、`webpublic` が作られないと
	// `GetPublicURL` が原本へ落ちるので、**EXIF の GPS がそのまま公開側へ出る**
	// — この PR が `entity/drive.go` 側で塞いだ穴と同じもの。
	// `SandboxedDecoderMaxBytes` は #3037 が新しく入れた上限なので、**それが
	// 原因で落ちる入力だけ**を「作れないなら受け取らない」に倒す (元から
	// デコードできない形式の扱いは変えない)。
	//
	// 条件に `hasStrippableMetadata` を入れてあるので、落とすものが無い画像は
	// 従来どおり通る (その場合は原本を出しても漏れない)。
	//
	// **AVIF だけは別に見る。** `hasStrippableMetadata` は AVIF に false を
	// 返す — 「AVIF は寸法に関わらず webpublic を作る枝が別にある」ことが
	// 前提だが、**デコードできなければその枝も動かない**。AVIF の原本は
	// Mastodon / MS Edge が表示できないので、通すと壊れた添付になる。
	//
	// **`backend.Put` より前に置く (#3037 レビュー 3 周目)。** 後ろに置くと
	// 本体だけがストレージに残り、`drive_file` 行が無いので
	// `UsageByUser` にも `DeleteOrphans` (行ベース) にも乗らない =
	// **恒久的にリークする**。実測で拒否 1 回あたり 34,603,050 バイトが
	// 残った。分割アップロードは `discardChunkedObject` が消すので
	// 残らないが、`drive/files/create` と `upload-from-url` は残る。
	if isMimeImage(info.MimeType) && imagedecode.ExceedsSandboxedDecoderSize(info.Body) &&
		(hasStrippableMetadata(info.Body, info.MimeType) || info.MimeType == "image/avif") {
		return nil, ErrUndecodableImage
	}
	// **デコードに必要な量が予算を超える画像も受け取らない (#4551)。** 上と同じ
	// 理由で、`backend.Put` より前に置く。判定は宣言 (ヘッダ) だけを読み、上限は
	// decodeImage と同じ。
	//
	// 落とすメタデータの有無には関わらない (上の判定と違う): 受け取っても
	// サムネイルも webpublic も作れず、センシティブの判定も通らない。
	if isMimeImage(info.MimeType) {
		over, err := s.exceedsDecodeBudget(ctx, info.Body)
		if err != nil {
			return nil, err
		}
		if over {
			return nil, ErrImageExceedsDecodeBudget
		}
	}

	backend := ResolveStorage(s.storage)
	storedInternal := StorageIsLocal(backend)

	var accessKey, url string
	// 原本の書き込みは、代替画像の生成と並行に走らせる (#3996)。結果は
	// サムネイル・webpublic の書き込みと一緒に待つ (waitStoredObjects)。
	//
	// 原本の書き込みが失敗したら altCtx を取り消し、代替画像の生成を止める。
	// 逐次だった頃は原本の失敗で代替画像を作る前に戻っていたので、ストレージが
	// 落ちている間にデコードや ffmpeg を空回りさせない。止まるのは、メディア
	// 処理の枠の待ち (Acquire は ctx が切れていれば枠が空いていても失敗する) と
	// ffmpeg (CommandContext)。デコードは ctx を見ないが、枠を取る時点で原本が
	// 失敗していれば始まらない。返すのは原本のエラー (waitStoredObjects)。要求の
	// 中断では止まらない (ctx は入口で切り離してある。#4553)。
	var originalPut *pendingPut
	// 行を作る前に panic で抜けたときに、書いたオブジェクトを消す。行の無い
	// オブジェクトは容量にも掃除の対象にも数えられないので、後からは消せない。
	// 通常の失敗の後始末は、それぞれの場所 (waitStoredObjects と Create の後) が
	// 行う。
	var unowned uploadLeftovers
	defer func() { unowned.discard(backend) }()
	altCtx, cancelAlts := context.WithCancel(ctx)
	defer cancelAlts()
	if in.PreStored != nil {
		// chunked upload (#2313) は既に multipart で object を組み終えている。
		// ここで Put し直すと本体をもう一度丸ごと転送することになるので skip する。
		// 以降の gate (dedup / folder 所有権) を通らなかった場合の後始末は
		// 呼び出し側が行う。
		accessKey = in.PreStored.AccessKey
		url = in.PreStored.URL
	} else {
		var err error
		accessKey, err = newAccessKey()
		if err != nil {
			return nil, err
		}
		originalPut = startPut(backend, accessKey, info.Body, cancelAlts)
		unowned.pending = originalPut
	}

	// 画像/動画処理 (best-effort)
	var thumbnail, webpublic *ProcessedImage
	var blurhash *string
	var properties datatypes.JSON

	// Sensitive media detection をするかと、どの経路で判定するかは、代替画像を
	// 作る前に決める (#3995)。公式の detector で画像を判定するときは、
	// `ProcessAll` のデコードから判定用の縮小も作り、もう一度デコードしない。
	// system file は user 紐付きが無いので skip。alwaysMarkNsfw role policy が
	// true の user は既に IsSensitive=true で確定しているので detect の意味が
	// ない、skip して負荷を減らす (#1028)。
	detect := !in.IsSensitive && !rolePolicyForceSensitive && in.User != nil
	var sensSettings SensitiveSettings
	var sensRoute sensitiveRoute
	if detect {
		sensSettings = s.currentSensitiveSettings()
		sensRoute = s.sensitiveRouteFor(in.User, info.MimeType, sensSettings, profileAutoSensitive)
	}

	var detectionImage []byte
	alts := s.generateAlts(altCtx, in.Body, info.MimeType, sensRoute == sensitiveOfficialImage)
	if alts != nil {
		thumbnail = alts.thumbnail
		webpublic = alts.webpublic
		blurhash = alts.blurhash
		properties = alts.properties
		detectionImage = alts.detection
	}

	// サムネイル/webpublic を storage に保存
	var thumbnailURL, webpublicURL *string
	var thumbnailAccessKey, webpublicAccessKey *string
	var webpublicType *string

	unowned.pending = nil // ここからは waitStoredObjects が後始末を持つ
	stored, err := waitStoredObjects(backend, originalPut, thumbnail, webpublic)
	if err != nil {
		return nil, err
	}
	if originalPut != nil {
		url = stored.url
		unowned.keys = append(unowned.keys, accessKey)
	}
	if stored.thumbnailKey != "" {
		thumbnailURL = &stored.thumbnailURL
		thumbnailAccessKey = &stored.thumbnailKey
		unowned.keys = append(unowned.keys, stored.thumbnailKey)
	}
	if stored.webpublicKey != "" {
		webpublicURL = &stored.webpublicURL
		webpublicAccessKey = &stored.webpublicKey
		unowned.keys = append(unowned.keys, stored.webpublicKey)
		webpublicType = &webpublic.MimeType
	}

	now := time.Now()
	fileID := s.idGen.Generate(now)
	var userIDPtr *string
	var userHostPtr *string
	if in.User != nil {
		uid := in.User.ID
		userIDPtr = &uid
		userHostPtr = in.User.Host
	}
	f := &model.DriveFile{
		ID:       fileID,
		UserID:   userIDPtr,
		UserHost: userHostPtr,
		MD5:      info.MD5,
		// 検出した形式と食い違う拡張子は upstream と同じく足して補正する
		// (`Belmond.png` に JPEG を上げたら `Belmond.png.jpg`)。
		Name:       CorrectFilename(in.Name, ExtensionForMIME(info.MimeType)),
		Type:       info.MimeType,
		Size:       info.Size,
		Comment:    in.Comment,
		Blurhash:   blurhash,
		Properties: properties,
		// upstream DriveService.save は useObjectStorage で true/false を
		// 出し分ける。ここを true 固定にしていたため、オブジェクトストレージに
		// 保存したファイルまで「ローカル保存」と記録され、`/files/:accessKey`
		// がローカルを見に行って 404 になっていた (#2315)。
		StoredInternal:     storedInternal,
		URL:                url,
		ThumbnailURL:       thumbnailURL,
		WebpublicURL:       webpublicURL,
		WebpublicType:      webpublicType,
		AccessKey:          &accessKey,
		ThumbnailAccessKey: thumbnailAccessKey,
		WebpublicAccessKey: webpublicAccessKey,
		FolderID:           in.FolderID,
		IsSensitive:        in.IsSensitive,
		RequestIP:          in.RequestIP,
		RequestHeaders:     in.RequestHeaders,
	}

	// Sensitive media detection フック。判定するかは上で決めてある。
	if detect {
		f.IsSensitive = s.judgeSensitive(ctx, sensRoute, in.Body, info.MimeType, sensSettings, detectionImage)
	}

	unowned.keys = nil
	if err := s.fileRepo.Create(f); err != nil {
		// ロールバックとして storage を削除する
		_ = backend.Delete(accessKey)
		if thumbnailAccessKey != nil {
			_ = backend.Delete(*thumbnailAccessKey)
		}
		if webpublicAccessKey != nil {
			_ = backend.Delete(*webpublicAccessKey)
		}
		return nil, err
	}
	// system file (in.User == nil) は誰の UI にも反映する必要が無いので
	// stream publish 系を skip する。publishEvent / mainStreamPublisher は
	// それぞれ userID を必要とする。
	if in.User != nil {
		// upstream は packedFile (self) を drive channel に送る (#2002)。
		s.publishEvent(in.User.ID, "fileCreated", s.entityPacker.PackDriveFileSelf(f, s.idGen))
		// Misskey本家DriveService.addFileはdrive topicに加えてmainにも
		// driveFileCreatedをemitしてUploader自身のUI(ドロップアップロード等)
		// を即時反映させる(TS: DriveService.ts:665)。
		if s.mainStreamPublisher != nil {
			s.mainStreamPublisher.PublishMainEvent(in.User.ID, "driveFileCreated", s.entityPacker.PackDriveFileSelf(f, s.idGen))
		}
	}
	// chartHook は user nil でも発火させる: bytes / count は instance-wide
	// stats なので custom emoji 等の system file もインスタンスストレージの
	// 一部として計上したい (uploader UI 反映の publishEvent とは異なる扱い)。
	if s.chartHook != nil {
		s.chartHook.OnFileUploaded(f)
	}
	return f, nil
}

// sensitiveRoute is how one upload is judged for sensitive media.
type sensitiveRoute int

const (
	// sensitiveSkip: 判定しない (非センシティブ)。
	sensitiveSkip sensitiveRoute = iota
	// sensitiveSilenced: mediaSilencedHosts のリモートユーザー (無条件でセンシティブ)。
	sensitiveSilenced
	// sensitiveLegacy: 旧来の SensitiveDetector にバイト列を渡す。
	sensitiveLegacy
	// sensitiveOfficialFrames: 公式 detector に動画 / APNG のフレームを渡す。
	sensitiveOfficialFrames
	// sensitiveOfficialImage: 公式 detector に 299x299 へ正規化した画像を渡す。
	sensitiveOfficialImage
)

// currentSensitiveSettings returns the live sensitive detection settings.
func (s *Service) currentSensitiveSettings() SensitiveSettings {
	if s.sensitiveSettingsProvider != nil {
		return s.sensitiveSettingsProvider()
	}
	return SensitiveSettings{Config: s.sensitiveCfg}
}

// sensitiveRouteFor decides how an upload of mime by user is judged.
// autoSensitive is the uploader's profile setting, which adopts the
// detection result even when the instance does not set the flag
// automatically.
//
// 判定の前にデコード済みの像を使い回せるかを決めるため、`judgeSensitive` から
// 分けてある (#3995)。どの経路でも判定は best-effort で、失敗は非センシティブ。
func (s *Service) sensitiveRouteFor(user *model.User, mime string, settings SensitiveSettings, autoSensitive bool) sensitiveRoute {
	cfg := settings.Config

	// mediaSilencedHosts: リモートユーザーのホストが silenced ならば無条件 sensitive
	if user.Host != nil && IsSilencedHost(*user.Host, cfg.SilencedHosts) {
		return sensitiveSilenced
	}

	// 公式 sensitive-detector (2026.7.0) は meta の API URL 設定時のみ有効。
	officialEnabled := s.officialSensitiveDetector != nil && strings.TrimSpace(settings.Official.APIURL) != ""

	if !(cfg.SetFlagAutomatically || autoSensitive) || (s.sensitiveDetector == nil && !officialEnabled) {
		return sensitiveSkip
	}

	isLocal := user.Host == nil || *user.Host == ""
	if !ShouldDetect(cfg, isLocal) {
		return sensitiveSkip
	}

	if officialEnabled {
		// upstream は `image/apng` を動画側 (FFmpeg フレーム抽出) に流す。mk-go の
		// mime 検出は APNG を image/vnd.mozilla.apng と報告するため両方受ける。
		isAPNG := mime == "image/apng" || mime == "image/vnd.mozilla.apng"
		if (IsVideoMIME(mime) || isAPNG) && cfg.EnableForVideos {
			return sensitiveOfficialFrames
		}
		if IsVideoMIME(mime) {
			// 動画で enableForVideos=false は判定しない (upstream analyzeVideo)。
			return sensitiveSkip
		}
		if !isMimeImage(mime) {
			// upstream の isMimeImage('sharp-convertible-image-with-bmp') guard 相当。
			return sensitiveSkip
		}
		return sensitiveOfficialImage
	}

	// 動画チェック: enableForVideos が false なら動画はスキップ
	if IsVideoMIME(mime) && !cfg.EnableForVideos {
		return sensitiveSkip
	}
	return sensitiveLegacy
}

// detectSensitive runs sensitive media detection based on meta config.
// ベストエフォート: detector 未設定やエラー時は false を返す。
//
// **プロフィールの autoSensitive は見ない** (常に false を渡す)。アップロードの経路は
// `Upload` が `sensitiveRouteFor` へプロフィールの値を渡すので、ここを通さない (#4057)。
//
// ctx が切れたら detector 呼び出しもキャンセルされる (#749)。`Upload` は要求の
// 中断から切り離した ctx を渡すので、アップロードの判定は途中で止まらない (#4553)。
func (s *Service) detectSensitive(ctx context.Context, user *model.User, body []byte, mime string) bool {
	settings := s.currentSensitiveSettings()
	return s.judgeSensitive(ctx, s.sensitiveRouteFor(user, mime, settings, false), body, mime, settings, nil)
}

// judgeSensitive runs the detection chosen by sensitiveRouteFor.
//
// normalized is the image already normalized for the official detector
// (ImageAlts.Detection). nil means "not prepared" and the image is decoded
// and normalized here as before.
func (s *Service) judgeSensitive(ctx context.Context, route sensitiveRoute, body []byte, mime string, settings SensitiveSettings, normalized []byte) bool {
	cfg := settings.Config
	switch route {
	case sensitiveSilenced:
		return true
	case sensitiveOfficialFrames:
		return s.detectSensitiveOfficialFrames(ctx, body, mime, cfg, settings.Official)
	case sensitiveOfficialImage:
		return s.detectSensitiveOfficialImage(ctx, body, mime, cfg, settings.Official, normalized)
	case sensitiveLegacy:
		score, err := s.sensitiveDetector.Detect(ctx, body, mime)
		if err != nil {
			// detector が落ちていても upload 自体は通す best-effort 実装だが、
			// silently 飲み込むと「自動付与が動いていない」ことに operator が
			// 気付けない (#750)。warn ログだけ残す。body 内容は出さない (privacy)。
			slog.Warn("drive: sensitive detector failed", "mime", mime, "err", err)
			return false
		}
		return score >= SensitivityThreshold(cfg.Sensitivity)
	default:
		return false
	}
}

// detectSensitiveOfficialFrames runs the upstream 2026.7.0 detection
// pipeline for videos and APNG: フレーム抽出して batch 判定 + 割合集約。
// すべての失敗は fail-open (非センシティブ)。
func (s *Service) detectSensitiveOfficialFrames(ctx context.Context, body []byte, mime string, cfg SensitiveConfig, official OfficialDetectorSettings) bool {
	threshold := OfficialSensitivityThreshold(cfg.Sensitivity)
	extractor, ok := s.videoProcessor.(DetectionFrameExtractor)
	if !ok {
		slog.Warn("drive: official sensitive detection for videos requires FFmpeg video processor", "mime", mime)
		return false
	}
	frames, err := extractor.ExtractDetectionFrames(ctx, body)
	if err != nil || len(frames) == 0 {
		if err != nil {
			slog.Warn("drive: detection frame extraction failed", "mime", mime, "err", err)
		}
		return false
	}
	predictions := s.officialSensitiveDetector.DetectMany(ctx, frames, official)
	// 判定に成功したフレームのみ集約する。0 件なら false (upstream の
	// results.length > 0 ガード = 全動画センシティブ化バグの回避)。
	var judged []bool
	for _, preds := range predictions {
		if preds == nil {
			continue
		}
		sensitive, _ := JudgePredictions(preds, threshold)
		judged = append(judged, sensitive)
	}
	return AggregateFrameJudgements(judged, threshold)
}

// detectSensitiveOfficialImage runs the upstream 2026.7.0 detection pipeline
// for still images: 299x299 PNG に正規化して単発判定。すべての失敗は
// fail-open (非センシティブ)。
func (s *Service) detectSensitiveOfficialImage(ctx context.Context, body []byte, mime string, cfg SensitiveConfig, official OfficialDetectorSettings, normalized []byte) bool {
	threshold := OfficialSensitivityThreshold(cfg.Sensitivity)

	if normalized == nil {
		// **ここも枠を取る (#3037)。** `NormalizeImageForDetection` は
		// `decodeImage` (= `DecodeWithPixelCap(body, UpstreamMaxPixels)`) +
		// `imaging.Fill` で、`processImage` と**同じ cap・同じ大きさ**の中間
		// バッファを確保する。枠の外に置くと、並行アップロードのぶんだけ
		// 無制限に積み上がって「同時にデコードする本数を縛る」という枠の不変条件が
		// 成立しない。
		//
		// アップロードの経路では、ふつうは `ProcessAll` が同じ枠の中で作った
		// 縮小が渡ってくるのでここへは来ない (#3995)。来るのは、デコードに
		// 失敗した画像 (ここでも失敗する)、`ProcessAllWithDetection` を持たない
		// processor の場合。
		//
		// 枠は縮小が済んだら返す。下の detector は外への HTTP なので、持ったまま
		// 待つとほかのアップロードの代替画像が止まる。
		release, slotOK := s.acquireMediaSlot(ctx)
		if !slotOK {
			slog.Warn("drive: センシティブ判定の枠を待っている間に中断されました", "mime", mime)
			return false
		}
		var err error
		func() {
			defer release()
			normalized, err = NormalizeImageForDetection(body, mime)
		}()
		if err != nil {
			slog.Warn("drive: image normalization for detection failed", "mime", mime, "err", err)
			return false
		}
	}
	predictions := s.officialSensitiveDetector.DetectMany(ctx, [][]byte{normalized}, official)
	if len(predictions) == 0 || predictions[0] == nil {
		return false
	}
	sensitive, _ := JudgePredictions(predictions[0], threshold)
	return sensitive
}

// generateAltsResult holds the results of image/video processing.
type generateAltsResult struct {
	thumbnail  *ProcessedImage
	webpublic  *ProcessedImage
	blurhash   *string
	properties datatypes.JSON
	// detection is ImageAlts.Detection (#3995). nil unless requested.
	detection []byte
}

// generateAlts runs image or video processing on the uploaded file.
// processor が nil の場合や処理失敗時は nil を返す (best-effort)。
//
// **同時実行枠を取ってから走る。** デコードは 1 枚で数百 MB を確保しうるので、
// 並行アップロードで掛け算されるとプロセスごと落ちる (Go の大確保失敗は
// `throw("out of memory")` で recover できない)。枠が空くまで待つのは、
// アップロード自体を失敗させるより背圧として素直なため。
//
// withDetection も立っていれば、同じデコードからセンシティブ判定に渡す縮小も
// 作る (#3995)。processor が対応していなければ作らない (判定の側がデコードする)。
func (s *Service) generateAlts(ctx context.Context, body []byte, mimeType string, withDetection bool) *generateAltsResult {
	image := isMimeImage(mimeType) && s.imageProcessor != nil
	video := isMimeVideo(mimeType) && s.videoProcessor != nil
	if !image && !video {
		return nil
	}
	if video {
		// **ffmpeg は枠の外で回す。** 別プロセスなので Go ヒープの中間バッファを
		// 1 つも抱えない一方、ffmpeg 自身は 1 本で何十秒も回りうるので、枠の
		// 内側に入れると**動画 1 本がその間ずっと枠を占有する**。既定枠は
		// `GOMAXPROCS / 2` (2 core の VPS では 1) なので、大きい動画 1 本で
		// 画像アップロードのサムネイル生成が全部止まる。
		//
		// **#3037 で ffmpeg 側に ctx と timeout を入れた**ので「何分でも
		// 居座る」ことは無くなったが、枠の外に置く判断は変えていない
		// (timeout は 60 秒で、枠 1 つがその間塞がるのは変わらない)。
		//
		// media proxy の枠も同じ理由で「囲むのは decode/resize/encode だけ」と
		// 決めてある (`internal/core/mediaproxy/cpulimit.go`)。
		thumb, _ := s.videoProcessor.GenerateThumbnail(ctx, body, mimeType)
		if thumb != nil {
			return &generateAltsResult{thumbnail: thumb}
		}
		return nil
	}

	release, ok := s.acquireMediaSlot(ctx)
	if !ok {
		// **ctx が切れたときだけここへ来る。** Upload で原本の書き込みが失敗して代替画像の
		// 生成を止めた (#3996) 状態なので、作っても捨てられる。nil を返し、原本の失敗は
		// 同じ要求でエラーとして返る。要求の中断ではここへ来ない (#4553)。
		slog.Warn("drive: メディア処理の枠を待っている間に中断されました", "mimeType", mimeType)
		return nil
	}
	defer release()
	return s.processImage(body, mimeType, withDetection)
}

// exceedsDecodeBudget reports whether the header of an uploaded image declares
// more than the decode budget of drive (imagedecode.ExceedsDecodeBudget with
// the cap that decodeImage uses). The error is the context's: it ended while an
// AVIF waited for a media processing slot. Upload passes a context that is not
// cancelled, so it does not get this error.
//
// **ふつうはメディア処理の枠を取らない。** 取ると、原本の書き込みが枠の空きを
// 待つことになり、書き込みと代替画像の生成を並行に進める形 (#3996) が崩れる。
// ヘッダを読むだけで、ラスタは確保しない。
//
// **AVIF だけは枠を取る。** デコーダが、寸法を読むだけでも入力を丸ごと 2 回写す
// (imagedecode.HeaderReadCopiesInput。drive が画像として扱う形式で当たるのは
// AVIF だけ)。枠の外に置くと、入力を写す本数が「同時にアップロードしている数」に
// なる。代わりに、AVIF ではストレージが落ちていても先に枠を待つ (#3996 が
// 避けた形。害は待ち時間だけ)。WebP の wasm デコーダは、起動はするがヘッダの
// 分しか読まないので枠の外に残す。
//
// **枠を待つ間に ctx が切れたら、判定せずにエラーで戻る。** false を返して
// 先へ進めると、この後ろには ctx を見る段が無いので、予算を超える AVIF が
// 代替画像なしで保存されて確定する (断るはずの形がそのまま残る)。
func (s *Service) exceedsDecodeBudget(ctx context.Context, body []byte) (bool, error) {
	if imagedecode.HeaderReadCopiesInput(body) {
		release, ok := s.acquireMediaSlot(ctx)
		if !ok {
			return false, fmt.Errorf("wait for a media processing slot: %w", context.Cause(ctx))
		}
		defer release()
	}
	return imagedecode.ExceedsDecodeBudget(body, imagedecode.UpstreamMaxPixels), nil
}

// acquireMediaSlot takes one processing slot, returning the release func.
//
// ok=false は ctx が切れた場合だけ。**待ちに固有の上限は置かない** — media proxy
// と違って途中で 503 に倒さないのは、代替画像を作れなかったアップロードは**やり直しが
// 効かない**ため (ファイル自体は保存済みで、サムネイルだけが恒久的に欠ける)。利用者が
// 接続を切っても待ち続ける (#4553)。枠の中はデコードと縮小だけで、外を待つ処理は
// 無いので、待ちはいずれ終わる。
//
// **取った semaphore をクロージャに捕まえる。** `SetMediaProcessingConcurrency`
// は `s.mediaSlots` を差し替えるので、解放時にフィールドを読み直すと acquire
// したのと別の Weighted へ Release が入り `semaphore: released more than held`
// で **panic してプロセスが落ちる** (`mediaproxy.acquireCPU` と同じ理由)。
//
// 枠が未配線 (テストが Service を構造体リテラルで組んだ場合など) なら
// 素通しする。`NewService` は必ず張るので production では起きない
// (`TestMediaProcessingConcurrency_Defaults` が固定)。
func (s *Service) acquireMediaSlot(ctx context.Context) (func(), bool) {
	slots := s.mediaSlots
	if slots == nil {
		return func() {}, true
	}
	if err := slots.Acquire(ctx, 1); err != nil {
		return nil, false
	}
	var released bool
	return func() {
		if released {
			return
		}
		released = true
		slots.Release(1)
	}, true
}

// processImage runs all image processing steps (best-effort).
func (s *Service) processImage(body []byte, mimeType string, withDetection bool) *generateAltsResult {
	if bp, ok := s.imageProcessor.(BatchImageProcessor); ok {
		return processImageOnce(bp, body, mimeType, withDetection)
	}
	result := &generateAltsResult{}

	// 寸法取得
	w, h, err := s.imageProcessor.GetDimensions(body, mimeType)
	if err == nil && (w > 0 || h > 0) {
		props := map[string]int{"width": w, "height": h}
		if data, err := json.Marshal(props); err == nil {
			result.properties = datatypes.JSON(data)
		}
	}

	// BlurHash
	if hash, err := s.imageProcessor.CalculateBlurhash(body, mimeType); err == nil && hash != "" {
		result.blurhash = &hash
	}

	// サムネイル
	result.thumbnail, _ = s.imageProcessor.GenerateThumbnail(body, mimeType)

	// Webpublic
	result.webpublic, _ = s.imageProcessor.GenerateWebpublic(body, mimeType)

	return result
}

// processImageOnce is processImage for processors that decode once (#3609).
// 読めない画像は代替画像なしで続行する (アップロードは拒否しない)。
func processImageOnce(bp BatchImageProcessor, body []byte, mimeType string, withDetection bool) *generateAltsResult {
	result := &generateAltsResult{}
	var alts *ImageAlts
	if dp, ok := bp.(DetectionImageProcessor); ok && withDetection {
		alts = dp.ProcessAllWithDetection(body, mimeType)
	} else {
		alts = bp.ProcessAll(body, mimeType)
	}
	if alts == nil {
		return result
	}
	result.detection = alts.Detection
	if alts.Width > 0 || alts.Height > 0 {
		props := map[string]int{"width": alts.Width, "height": alts.Height}
		if data, err := json.Marshal(props); err == nil {
			result.properties = datatypes.JSON(data)
		}
	}
	if alts.Blurhash != "" {
		result.blurhash = &alts.Blurhash
	}
	result.thumbnail = alts.Thumbnail
	result.webpublic = alts.Webpublic
	return result
}

// Show returns the file with id. Owners can read their own files; moderators
// (when a roleChecker is wired) can read any file. Matches upstream Misskey
// drive/files/show.ts semantics so admin moderation surfaces and remote-media
// detail views work without 403.
//
// 注意: write 経路 (Update / Delete) の moderator bypass は限定してある
// (findWritableFile)。moderator が他人のファイルにできるのは、センシティブの
// 付け外しと削除だけ (#3678。system 所有のファイルは削除もできない)。名前・
// フォルダ・説明文は所有者だけが変えられる。
// #499 で write 経路を所有者だけに絞ったが、admin/drive/* にはセンシティブを
// 付ける口も削除する口も無く、本家の frontend はどちらも drive/files/* を呼ぶ
// ので、moderation の操作ができなくなっていた。
func (s *Service) Show(user *model.User, id string) (*model.DriveFile, error) {
	if user == nil {
		return nil, errors.New("user is required")
	}
	f, err := s.fileRepo.FindByID(id)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrFileNotFound
	}
	return s.authorizeFileRead(user, f)
}

// ShowByURL is the url-keyed variant of Show used by drive/files/show's
// anyOf {url} param (#1564)。url / webpublicUrl / thumbnailUrl のいずれか一致
// で検索し、permission は Show と同じ owner or moderator。
func (s *Service) ShowByURL(user *model.User, url string) (*model.DriveFile, error) {
	if user == nil {
		return nil, errors.New("user is required")
	}
	f, err := s.fileRepo.FindByAnyURL(url)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrFileNotFound
	}
	return s.authorizeFileRead(user, f)
}

// authorizeFileRead is the shared read guard for Show / ShowByURL: the owner
// always may read; otherwise a moderator may (lazy 評価で owner 経路は role
// lookup を払わない)。read 認可規則を 1 箇所に集約して fileId / url 経路の
// drift を防ぐ (#1564 review)。
func (s *Service) authorizeFileRead(user *model.User, f *model.DriveFile) (*model.DriveFile, error) {
	if f.UserID != nil && *f.UserID == user.ID {
		return f, nil
	}
	if s.IsModerator(user.ID) {
		return f, nil
	}
	return nil, ErrAccessDenied
}

// IsModerator reports whether the user holds a moderator role via the wired
// RoleChecker (false when none is wired). handler 層 (attached-notes の
// moderator bypass、#1564) が参照する。
func (s *Service) IsModerator(userID string) bool {
	return s.roleChecker != nil && s.roleChecker.IsModerator(userID)
}

// findWritableFile loads the file for the write paths (Update / Delete).
// The owner may write; otherwise a moderator may, and byModerator is true so
// the caller can restrict what the moderator changes and write the
// moderation log. Anyone else gets ErrAccessDenied.
//
// 本家 drive/files/update.ts / delete.ts と同じく、所有者が居ないファイル
// (system のファイル、著者を materialize していないリモートの添付) も
// moderator は操作できる。ただし system 所有のファイルの削除は Delete が拒む。
func (s *Service) findWritableFile(user *model.User, id string) (f *model.DriveFile, byModerator bool, err error) {
	if user == nil {
		return nil, false, errors.New("user is required")
	}
	f, err = s.fileRepo.FindByID(id)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。
		if !repository.IsNotFound(err) {
			return nil, false, err
		}
		return nil, false, ErrFileNotFound
	}
	if f.UserID != nil && *f.UserID == user.ID {
		return f, false, nil
	}
	if s.IsModerator(user.ID) {
		return f, true, nil
	}
	return nil, false, ErrAccessDenied
}

// fileOwnerID returns the owner's id of f, or "" for a file without one.
func fileOwnerID(f *model.DriveFile) string {
	if f.UserID == nil {
		return ""
	}
	return *f.UserID
}

// logModeratorAction writes a moderation log entry for a moderator's action
// on another user's file. info は本家 DriveService の
// {fileId, fileUserId, fileUserUsername, fileUserHost} と同じ形。
func (s *Service) logModeratorAction(moderator *model.User, t moderationlog.LogType, f *model.DriveFile) {
	if !s.hasModerationLog() {
		return
	}
	info := map[string]any{
		"fileId":           f.ID,
		"fileUserId":       f.UserID,
		"fileUserUsername": nil,
		"fileUserHost":     nil,
	}
	if f.UserID != nil {
		// 本家は findOneByOrFail で引き、引けなければ例外になる。ここでは操作は
		// 済んでいるので、名前が引けなくてもログ自体は残す。
		owner, err := s.modLogUsers.FindByID(*f.UserID)
		if err != nil {
			slog.Warn("drive: moderation log owner lookup failed", "fileId", f.ID, "err", err)
		} else {
			info["fileUserUsername"] = owner.Username
			info["fileUserHost"] = owner.Host
		}
	}
	s.modLog.Log(context.Background(), moderator.ID, t, info)
}

// FindByHash returns every file of the user with the given md5 hash.
// upstream drive/files/find-by-hash は findBy({md5, userId}) で一致全件を
// 配列で返す (#1564 で最新 1 件 → 全件に修正)。一致 0 件は空 slice。
func (s *Service) FindByHash(user *model.User, md5 string) ([]*model.DriveFile, error) {
	if user == nil {
		return nil, errors.New("user is required")
	}
	return s.fileRepo.FindAllByMD5(user.ID, md5)
}

// Capacity returns the user's drive capacity in bytes derived from the
// driveCapacityMb role policy (1024*1024*driveCapacityMb), mirroring upstream
// drive.ts (`capacity: 1024 * 1024 * policies.driveCapacityMb`). Falls back to
// the default 100 MiB when no role checker is wired (#1769)。
func (s *Service) Capacity(userID string) int64 {
	mb := 100.0 // DefaultPolicies driveCapacityMb
	if s.roleChecker != nil {
		// **policyNumber を通す。** 素の `.(int)` だと小数の policy で
		// 型アサーションに失敗し、既定の 100MB を返してしまう。gate 側は
		// 小数を尊重するので、表示だけが実際の上限とずれる (#2611)。
		if v, ok := policyNumber(s.roleChecker.GetUserPolicies(userID)["driveCapacityMb"]); ok {
			mb = v
		}
	}
	return safemath.MulFloat64(mb, 1024*1024)
}

// UpdateInput holds the editable fields of a drive file.
type UpdateInput struct {
	Name        *string
	Comment     **string
	FolderID    **string
	IsSensitive *bool
}

// Update applies the non-nil fields to a drive file. The owner may change
// every field. A moderator may change only IsSensitive of another user's
// file; any other field returns ErrAccessDenied (#3678).
//
// 本家 drive/files/update.ts は `!isModerator && file.userId !== me.id` の
// ときだけ ACCESS_DENIED とし、moderator は他人のファイルの名前・フォルダ・
// 説明文も変えられる。Elythia は moderator にセンシティブの付け外しだけを
// 許す。モデレーションに要らない書き換えの権限を閉じるため
// (docs/divergence/security.md §6)。#499 で write 経路を所有者だけに絞り、
// #1948-16 でそれを本家との差として記録したが、センシティブの付け外しまで
// 閉じてしまっていたので #3678 で戻した。
func (s *Service) Update(user *model.User, id string, in UpdateInput) (*model.DriveFile, error) {
	f, byModerator, err := s.findWritableFile(user, id)
	if err != nil {
		return nil, err
	}
	if byModerator && (in.Name != nil || in.Comment != nil || in.FolderID != nil) {
		return nil, ErrAccessDenied
	}
	// mock の repository は保持している行をそのまま書き換えるので、比べる値は
	// 更新の前に取っておく。
	wasSensitive := f.IsSensitive
	ownerID := fileOwnerID(f)
	fields := map[string]any{}
	if in.Name != nil {
		// upstream DriveService.updateFile は values.name に validateFileName
		// を実行し、失敗時 InvalidFileNameError を投げる (#1564)。
		if !ValidateFileName(*in.Name) {
			return nil, ErrInvalidFileName
		}
		fields["name"] = *in.Name
	}
	if in.Comment != nil {
		fields["comment"] = *in.Comment
	}
	if in.FolderID != nil {
		// 宛先 folder の所有権チェック。upstream files/update は宛先 folder を
		// findOneBy({id, userId}) で引き、他人所有も「不在」として
		// NoSuchFolderError(ea8fb7a5) を返す。owner mismatch を ACCESS_DENIED に
		// すると folder 存在 oracle になるため ErrFolderNotFound に統一する (#1908)。
		if *in.FolderID != nil {
			folder, err := s.folderRepo.FindByID(**in.FolderID)
			if err != nil {
				// **DB 障害を not-found に丸めない** (#2799)。
				if !repository.IsNotFound(err) {
					return nil, err
				}
				return nil, ErrFolderNotFound
			}
			if folder.UserID == nil || *folder.UserID != ownerID {
				return nil, ErrFolderNotFound
			}
		}
		fields["folderId"] = *in.FolderID
	}
	if in.IsSensitive != nil {
		// alwaysMarkNsfw role policy が true の user のファイルは isSensitive を
		// false に変更できない (upstream DriveService.updateFile と同 logic、#1028)。
		//
		// 見るのは操作した人ではなく**ファイルの所有者**の policy (本家も
		// file.userId で引く、#3678)。moderator が他人のファイルを外そうとしても、
		// 所有者が alwaysMarkNsfw なら RESTRICTED_BY_ROLE になる。所有者の
		// 居ないファイルは本家の getUserPolicies(null) と同じく base の policy
		// (GetUserPolicies("")) で判定する。
		//
		// 所有者が admin で自分にも alwaysMarkNsfw を持つ場合も例外にしない
		// (= self-restriction)。「自分の role を override したい admin は role
		// 編集経由で剥がす」が公式の脱出経路。i/update の admin bypass とは目的が
		// 異なる: i/update は profile field 設定の意思表明への gate、drive Update
		// は実 file 属性の操作。
		if !*in.IsSensitive && wasSensitive && s.roleChecker != nil {
			policies := s.roleChecker.GetUserPolicies(ownerID)
			if policies != nil {
				if v, ok := policies["alwaysMarkNsfw"].(bool); ok && v {
					return nil, ErrCannotUnmarkSensitive
				}
			}
		}
		fields["isSensitive"] = *in.IsSensitive
	}
	if err := s.fileRepo.Update(f.ID, fields); err != nil {
		return nil, err
	}
	updated, err := s.fileRepo.FindByID(f.ID)
	if err != nil {
		return nil, err
	}
	// イベントは操作した人ではなく所有者の drive stream へ送る (本家
	// publishDriveStream(file.userId, ...))。所有者が居なければ送らない。
	s.publishEvent(ownerID, "fileUpdated", s.entityPacker.PackDriveFileSelf(updated, s.idGen))
	// 本家と同じく、値が実際に変わったときだけ残す。
	if byModerator && in.IsSensitive != nil && *in.IsSensitive != wasSensitive {
		t := moderationlog.LogUnmarkSensitiveDriveFile
		if *in.IsSensitive {
			t = moderationlog.LogMarkSensitiveDriveFile
		}
		s.logModeratorAction(user, t, f)
	}
	return updated, nil
}

// Delete removes a file from storage and the database. The owner or a
// moderator may delete it; a moderator deleting another user's file leaves a
// deleteDriveFile moderation log entry (#3678). A moderator cannot delete,
// even here, a system-owned file (IsSystemOwned) or a file a custom emoji
// uses as its image; the owner still can delete their own file.
func (s *Service) Delete(user *model.User, id string) error {
	f, byModerator, err := s.findWritableFile(user, id)
	if err != nil {
		return err
	}
	// **system 所有のファイルは moderator でも消させない (#3678)。** 本家は
	// moderator なら消せる。system 所有のファイルは、絵文字の画像 (#2999 /
	// #3014 / #2966 / #670 で複製したもの) などで、どの利用者の
	// drive 操作でも壊れないことを前提にしている。所有者の居ないリモートの添付
	// (userHost 付き) は system 所有ではないので、本家と同じく消せる。
	// センシティブの付け外しは system 所有でも許す (Update は見ない)。
	// 所有者の経路に system 所有のファイルは来ないので、byModerator は見ない。
	if IsSystemOwned(f) {
		return ErrAccessDenied
	}
	// **絵文字が画像として使っているファイルも、moderator には消させない
	// (#3678)。** system 所有でなくても、TS 版から移行した絵文字・#2999 /
	// #3014 より前に登録した絵文字・#3865 より前に `admin/emoji/add` の `url`
	// 直接指定で登録した絵文字は、
	// 利用者 (多くは管理者やモデレーター) のファイルを指したまま残っている。
	// それを絵文字の管理権限を持たない moderator がここから消すと、絵文字の
	// 画像が 404 になる。絵文字は絵文字の管理から消す。数えるのはローカルの
	// 絵文字だけで、URL の照合は孤児 cleanup の guard と同じ (repository の
	// IsReferencedByEmoji)。リモートの絵文字を数えると、リモートのアカウントが
	// Emoji タグの icon.url にこちらのファイルの URL を入れるだけで、そのファイルを
	// moderator の削除から守れてしまう。所有者本人の削除は今までどおり止めない
	// (本人が消せば壊れるのは #3678 より前から同じ)。
	if byModerator {
		referenced, err := s.fileRepo.IsReferencedByEmoji(f.ID)
		if err != nil {
			return err
		}
		if referenced {
			return ErrAccessDenied
		}
	}
	if err := s.deleteFileObjects(f); err != nil {
		return err
	}
	if err := s.fileRepo.Delete(f); err != nil {
		return err
	}
	// upstream は fileDeleted に file.id (文字列) だけを、所有者の drive stream
	// へ送る (#2002)。
	s.publishEvent(fileOwnerID(f), "fileDeleted", f.ID)
	if s.chartHook != nil {
		s.chartHook.OnFileDeleted(f)
	}
	if byModerator {
		s.logModeratorAction(user, moderationlog.LogDeleteDriveFile, f)
	}
	return nil
}

// DeleteSystemFile removes a system-owned file (userId IS NULL) by id (#2966).
//
// **所有者チェックを通せないので別の口にする。** `Delete` は
// `findWritableFile` が user を要求するが、絵文字の実体として作るファイルは
// 誰のものでもない。代わりに**「利用者のファイルではないこと」を確かめる** —
// id を取り違えたときに利用者のファイルを消さないため。
//
// 承認が途中で失敗したときの後始末に使う。存在しない id は成功として扱う
// (二重に呼ばれても壊れない)。
func (s *Service) DeleteSystemFile(id string) error {
	if id == "" {
		return nil
	}
	f, err := s.fileRepo.FindByID(id)
	if err != nil {
		if repository.IsNotFound(err) {
			return nil
		}
		return err
	}
	if f.UserID != nil || f.UserHost != nil {
		// **利用者のファイルは消さない。** 呼び出し側が id を取り違えたときに
		// 申請者のファイルを消すのが最悪の壊れ方なので、ここで止める。
		//
		// **`userHost` も見る (レビュー M1)。** `userId IS NULL` かつ
		// `userHost` 付きの行は、著者をまだ materialize していないリモートの
		// 添付ファイル (#2717) で、**表示中の note が参照している**。
		// `orphanWhere` (`internal/repository/drive_file.go`) も同じ理由で
		// `"userHost" IS NULL` を要求しており、そちらより緩いと守る範囲が
		// 食い違う。
		return ErrAccessDenied
	}
	if err := s.deleteFileObjects(f); err != nil {
		return err
	}
	if err := s.fileRepo.Delete(f); err != nil {
		return err
	}
	if s.chartHook != nil {
		s.chartHook.OnFileDeleted(f)
	}
	// **イベントは出さない。** `publishEvent` は利用者の stream 宛てで、
	// system ファイルには宛先が無い。
	return nil
}

// deleteByHostBatchSize is how many files DeleteAllByHost handles at once.
const deleteByHostBatchSize = 100

// DeleteAllByHost physically deletes every drive file uploaded from the given
// remote host, deletes the rows and decrements drive usage charts, a batch of
// files at a time.
// Used by admin/federation/delete-all-files (upstream iterates driveService
// .deleteFile per file). Unlike Delete it performs no owner check (an admin
// purges another instance's files). Storage deletes are best-effort so a single
// missing object does not abort the purge; the chart hook decrements usage per
// file. Returns the number of rows deleted (#1772)。
//
// **読んだ行だけを、id で名指しして消す (#4588)。** ホスト名でまとめて消すと、読んだ後に
// 増えた行まで消え、その実体を指すものが無くなる。全件を読み込まないので、ファイルの多い
// ホストでもメモリを使い切らない。途中で失敗しても、もう一度呼べば残りから続けられる。
func (s *Service) DeleteAllByHost(host string) (int64, error) {
	if host == "" {
		return 0, nil
	}
	var total int64
	afterID := ""
	for {
		files, err := s.fileRepo.ListByHost(host, afterID, deleteByHostBatchSize)
		if err != nil {
			return total, err
		}
		if len(files) == 0 {
			return total, nil
		}
		ids := make([]string, len(files))
		for i, derr := range s.DeleteFilesObjects(files) {
			ids[i] = files[i].ID
			if derr != nil {
				slog.Warn("drive: delete-all-by-host storage delete failed", "host", host, "fileId", files[i].ID, "err", derr)
			}
		}
		n, err := s.fileRepo.DeleteByIDs(ids)
		if err != nil {
			return total, err
		}
		total += n
		// usedRemote / instanceChart 等の使用量を per-file で減算する。行を消せた後で行う
		// (消せなかった行は次に呼ばれたときも読むので、先に減算すると二重に減る)。
		if s.chartHook != nil {
			for _, f := range files {
				s.chartHook.OnFileDeleted(f)
			}
		}
		afterID = files[len(files)-1].ID
	}
}

// CreateFolder creates a new drive folder owned by user.
func (s *Service) CreateFolder(user *model.User, name string, parentID *string) (*model.DriveFolder, error) {
	if user == nil {
		return nil, errors.New("user is required")
	}
	if parentID != nil {
		parent, err := s.folderRepo.FindByID(*parentID)
		if err != nil {
			// **DB 障害を not-found に丸めない** (#2799)。
			if !repository.IsNotFound(err) {
				return nil, err
			}
			return nil, ErrFolderNotFound
		}
		// upstream folders/create は parent を findOneBy({id, userId: me.id}) で
		// 引き、他人所有 parent も「不在」として NO_SUCH_FOLDER を返す (#1831)。
		if parent.UserID == nil || *parent.UserID != user.ID {
			return nil, ErrFolderNotFound
		}
	}
	userID := user.ID
	f := &model.DriveFolder{
		ID:       s.idGen.Generate(time.Now()),
		Name:     name,
		UserID:   &userID,
		ParentID: parentID,
	}
	if err := s.folderRepo.Create(f); err != nil {
		return nil, err
	}
	// upstream folders/create は publishDriveStream(me.id, 'folderCreated',
	// folderObj) を発火する (#1564)。body は packed folder。
	s.publishFolderEvent(user.ID, "folderCreated", entity.PackDriveFolder(f, s.idGen))
	return f, nil
}

// ShowFolder returns the folder with id, ensuring the user owns it.
func (s *Service) ShowFolder(user *model.User, id string) (*model.DriveFolder, error) {
	if user == nil {
		return nil, errors.New("user is required")
	}
	f, err := s.folderRepo.FindByID(id)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrFolderNotFound
	}
	// upstream folders/{show,update,delete} は findOneBy({id, userId: me.id}) で
	// 他人所有 folder を「不在」と区別せず NO_SUCH_FOLDER(404) を返す。owner
	// mismatch を ACCESS_DENIED(403) にすると folder ID 存在 oracle になる (mild
	// IDOR)。ErrFolderNotFound に統一して 404 に揃える (#1831)。
	if f.UserID == nil || *f.UserID != user.ID {
		return nil, ErrFolderNotFound
	}
	return f, nil
}

// UpdateFolderInput holds the editable fields of a drive folder.
type UpdateFolderInput struct {
	Name     *string
	ParentID **string
}

// UpdateFolder applies the non-nil fields to a folder owned by user.
func (s *Service) UpdateFolder(user *model.User, id string, in UpdateFolderInput) (*model.DriveFolder, error) {
	f, err := s.ShowFolder(user, id)
	if err != nil {
		return nil, err
	}
	fields := map[string]any{}
	// 本家は `if (ps.name) folder.name = ps.name;` なので、空の name は名前を
	// 変えない (#3369)。
	if in.Name != nil && *in.Name != "" {
		fields["name"] = *in.Name
	}
	if in.ParentID != nil {
		if *in.ParentID != nil {
			// upstream folders/update: parentId === folder.id は即
			// recursiveNesting (#1564)。
			if **in.ParentID == f.ID {
				return nil, ErrRecursiveNesting
			}
			parent, err := s.folderRepo.FindByID(**in.ParentID)
			if err != nil {
				// **DB 障害を not-found に丸めない** (#2799)。
				if !repository.IsNotFound(err) {
					return nil, err
				}
				// folders/update では parent が未存在のときに upstream は
				// NO_SUCH_PARENT_FOLDER (#977) を返すので、target 不在の
				// ErrFolderNotFound と区別する。
				return nil, ErrParentFolderNotFound
			}
			// upstream folders/update は parent を findOneBy({id, userId: me.id})
			// で引き、他人所有 parent も「不在」として NO_SUCH_PARENT_FOLDER を
			// 返す (#1831、update.ts の noSuchParentFolder)。
			if parent.UserID == nil || *parent.UserID != user.ID {
				return nil, ErrParentFolderNotFound
			}
			// upstream checkCircle: 新 parent の祖先 chain に folder 自身が
			// いたら循環 (#1564)。mk-go は過去に循環を作れてしまっていたため、
			// 既存の循環 data でも無限 loop しないよう visited set で打ち切る。
			if ok, err := s.folderAncestorContains(parent.ParentID, f.ID); err != nil {
				return nil, err
			} else if ok {
				return nil, ErrRecursiveNesting
			}
		}
		fields["parentId"] = *in.ParentID
	}
	if err := s.folderRepo.Update(f.ID, fields); err != nil {
		return nil, err
	}
	updated, err := s.folderRepo.FindByID(f.ID)
	if err != nil {
		return nil, err
	}
	// upstream folders/update は publishDriveStream(me.id, 'folderUpdated',
	// folderObj) を発火する (#1564)。
	s.publishFolderEvent(user.ID, "folderUpdated", entity.PackDriveFolder(updated, s.idGen))
	return updated, nil
}

// folderAncestorContains walks the parent chain starting at startParentID and
// reports whether targetID appears in it (upstream folders/update の
// checkCircle 相当)。walk 中の FindByID 失敗は「循環なし」に潰さず error と
// して伝播する: 一時的な DB 障害で循環チェックを skip して循環 parentId を
// commit してしまうと、read 経路の parent 再帰が壊れる (upstream の
// findOneByOrFail も request ごと失敗させる)。なお DeleteFolder は子持ち
// folder を消せないため dangling parentId は通常発生しない。
func (s *Service) folderAncestorContains(startParentID *string, targetID string) (bool, error) {
	visited := map[string]struct{}{}
	cur := startParentID
	for cur != nil {
		if *cur == targetID {
			return true, nil
		}
		// 既存の循環 data に当たっても無限 loop しない。
		if _, seen := visited[*cur]; seen {
			return false, nil
		}
		visited[*cur] = struct{}{}
		anc, err := s.folderRepo.FindByID(*cur)
		if err != nil {
			return false, fmt.Errorf("walk folder ancestors: %w", err)
		}
		cur = anc.ParentID
	}
	return false, nil
}

// DeleteFolder removes an empty folder owned by user.
func (s *Service) DeleteFolder(user *model.User, id string) error {
	f, err := s.ShowFolder(user, id)
	if err != nil {
		return err
	}
	hasChildren, err := s.folderRepo.HasChildren(f.ID)
	if err != nil {
		return err
	}
	if hasChildren {
		return ErrFolderNotEmpty
	}
	if err := s.folderRepo.Delete(f); err != nil {
		return err
	}
	// upstream folders/delete は publishDriveStream(me.id, 'folderDeleted',
	// folder.id) を発火する (#1564)。body は packed folder ではなく id 文字列。
	s.publishFolderEvent(user.ID, "folderDeleted", f.ID)
	return nil
}

// randReader is the source of randomness for newAccessKey. Tests override
// this to exercise the error path.
var randReader io.Reader = rand.Reader

// newAccessKey returns a random 32-character hex string used as the storage
// access key (and the URL path component for LocalStorage).
func newAccessKey() (string, error) {
	b := make([]byte, 16)
	if _, err := io.ReadFull(randReader, b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// mimeAllowedByPolicy reports whether mime matches any pattern in the
// `uploadableFileTypes` role policy. raw は GetUserPolicies map から取り出した
// any 値で、想定は `[]string` または `[]any` (JSON unmarshal 経由)。nil (型付きの
// nil を含む) や型不一致 (= policy 未集約) は制限を加えず **allow** に倒す。**空の一覧は
// deny** にする (本家の `[].some(...)` が false になるのと同じ)。管理者が一覧を
// 空にしたのは「何も上げさせない」の意味なので、既定の許可に戻さない。
//
// パターン:
//   - "*" / "*/*" → 全許可
//   - "image/*" など末尾 "/*" → prefix match (= "image/" で始まる)
//   - それ以外 → 完全一致
func mimeAllowedByPolicy(mime string, raw any) bool {
	patterns := normalizeMimePatterns(raw)
	// 取り出せなかった (= policy 未集約) ケースは fail-soft で許可。空の一覧
	// (non-nil で 0 件) は下のループを抜けて拒否になる。
	if patterns == nil {
		return true
	}
	for _, p := range patterns {
		switch {
		case p == "*" || p == "*/*":
			return true
		case strings.HasSuffix(p, "/*"):
			if strings.HasPrefix(mime, p[:len(p)-1]) {
				return true
			}
		default:
			if mime == p {
				return true
			}
		}
	}
	return false
}

// normalizeMimePatterns coerces the `uploadableFileTypes` policy value into
// a []string. Accepts []string (DefaultPolicies), []any (JSON unmarshal),
// or nil. 各 entry は trim され、空文字は除外する (upstream の `type.trim()
// === ” continue` と同 logic)。
func normalizeMimePatterns(raw any) []string {
	switch v := raw.(type) {
	case nil:
		return nil
	case []string:
		// 型付きの nil (プラグインが「何も言わない」で返す []string(nil)) は
		// 未設定として扱う。明示的な空の一覧は nil でない []string{} だけ。
		if v == nil {
			return nil
		}
		out := make([]string, 0, len(v))
		for _, s := range v {
			s = strings.TrimSpace(s)
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		if v == nil {
			return nil
		}
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	default:
		return nil
	}
}

// hasModerationLog reports whether NewService received both moderation log
// dependencies.
func (s *Service) hasModerationLog() bool { return s.modLog != nil && s.modLogUsers != nil }
