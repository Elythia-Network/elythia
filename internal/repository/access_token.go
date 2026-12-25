package repository

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/pgarray"
	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"
)

// AccessTokenRepository provides data access for access tokens.
type AccessTokenRepository interface {
	FindByHash(hash string) (*model.AccessToken, error)
	// FindByHashOrToken は middleware 用の dual lookup。
	// upstream Misskey TS の AuthenticateService が
	//   WHERE hash = ? OR token = ?
	// で参照している pattern を 1 query に集約する。
	//
	//  - miauth/gen-token は hash = sha256(token) で保存 → hash 列で hit
	//  - auth/accept は hash = sha256(token + app.secret) で保存 → token 列で hit
	//  - 本家の app 認証のクライアントは i = sha256(accessToken + appSecret) を
	//    送る → 提示された値 (小文字) が hash 列で hit (#3490、本家
	//    AuthenticateService の `hash: token.toLowerCase()`)
	//
	// 3 経路を 1 query にすることで middleware ホットパスでの追加 round trip を
	// 避けつつ、app-issued token も miauth token も一律で resolve できる (#910)。
	FindByHashOrToken(hash, rawToken string) (*model.AccessToken, error)
	FindByID(id string) (*model.AccessToken, error)
	ListByUserID(userID string) ([]*model.AccessToken, error)
	// ListAuthorizedApps は /i/authorized-apps 用。upstream は
	// accessTokensRepository.find({where:{userId, appId: Not(IsNull())}, take,
	// skip, order:{id}}) で「app に紐づく token のみ」を limit/offset/sort 付きで
	// 返す (authorized-apps.ts)。App を Preload して呼び出し側が App entity を
	// 組み立てられるようにする。sortAsc=false で id DESC (= sort 'desc' / default)。
	ListAuthorizedApps(userID string, limit, offset int, sortAsc bool) ([]*model.AccessToken, error)
	// ListByUserIDPreloadApp は /i/apps 用に App を JOIN し、sort で
	// 順序を制御して返す。sort 値 (Misskey TS 互換):
	//   "+createdAt" → token.id DESC (新しい順)
	//   "-createdAt" → token.id ASC  (古い順)
	//   "+lastUsedAt" → lastUsedAt DESC
	//   "-lastUsedAt" → lastUsedAt ASC
	//   それ以外 ("" 含む) → token.id ASC (TS の default)
	ListByUserIDPreloadApp(userID, sort string) ([]*model.AccessToken, error)
	DeleteByID(id string) error
	// Create inserts a new access token. Used by the OAuth2 provider to mint a
	// token after a successful authorization-code exchange (#1899)。
	Create(token *model.AccessToken) error
	// TouchLastUsedAt sets lastUsedAt of each token id to the given time, in
	// one statement. A newer value already stored is kept (#3065).
	TouchLastUsedAt(at map[string]time.Time) error
	// SummarizeByApp counts tokens per app for admin/access-tokens/apps
	// (#3065): per appId, and per token name for tokens without an app (MiAuth
	// and OAuth). It returns at most limit groups, most tokens first, and the
	// number of all groups and tokens.
	SummarizeByApp(limit int) (groups []AccessTokenAppGroup, totalGroups, totalTokens int64, err error)
	// ListAdminScoped lists the tokens holding a read:admin:* or write:admin:*
	// permission, newest first, before untilID when it is not empty (#3065).
	ListAdminScoped(limit int, untilID string) ([]*model.AccessToken, error)
}

// AccessTokenAppGroup is one row of AccessTokenRepository.SummarizeByApp.
// 型は model に置く (testutil のモックが repository を import すると、repository の
// テストと循環する)。
type AccessTokenAppGroup = model.AccessTokenAppGroup

type accessTokenRepository struct {
	db *gorm.DB
}

// NewAccessTokenRepository creates a new AccessTokenRepository.
func NewAccessTokenRepository(db *gorm.DB) AccessTokenRepository {
	return &accessTokenRepository{db: db}
}

func (r *accessTokenRepository) Create(token *model.AccessToken) error {
	return r.db.Create(token).Error
}

func (r *accessTokenRepository) FindByHash(hash string) (*model.AccessToken, error) {
	if !storable(hash) {
		return nil, ErrNotFound
	}
	var token model.AccessToken
	if err := r.db.Where("hash = ?", hash).Preload("User").First(&token).Error; err != nil {
		return nil, err
	}
	return &token, nil
}

func (r *accessTokenRepository) FindByHashOrToken(hash, rawToken string) (*model.AccessToken, error) {
	if !storable(hash) || !storable(rawToken) {
		return nil, ErrNotFound
	}
	var token model.AccessToken
	// レプリカから読まない。認証のキャッシュが、失効の後の読み直しを TTL の間持つ (userRepository.FindByID と同じ)。
	if err := r.db.Clauses(dbresolver.Write).
		Where(`"hash" = ? OR "token" = ? OR "hash" = ?`, hash, rawToken, strings.ToLower(rawToken)).
		Preload("User").
		First(&token).Error; err != nil {
		return nil, err
	}
	return &token, nil
}

func (r *accessTokenRepository) FindByID(id string) (*model.AccessToken, error) {
	if !storable(id) {
		return nil, ErrNotFound
	}
	var token model.AccessToken
	if err := r.db.Where(`"id" = ?`, id).First(&token).Error; err != nil {
		return nil, err
	}
	return &token, nil
}

// ListByUserID returns all access tokens owned by the given user. Used
// by i/authorized-apps; ordering mirrors upstream (newest first).
func (r *accessTokenRepository) ListByUserID(userID string) ([]*model.AccessToken, error) {
	var tokens []*model.AccessToken
	if err := r.db.Where(`"userId" = ?`, userID).Order(`"id" DESC`).Find(&tokens).Error; err != nil {
		return nil, err
	}
	return tokens, nil
}

// ListAuthorizedApps は /i/authorized-apps 用。appId IS NOT NULL で raw token /
// miauth (appId NULL) を除外し、limit/offset/sort 付きで返す。Preload("App") で
// app entity を組み立てられるようにする。
func (r *accessTokenRepository) ListAuthorizedApps(userID string, limit, offset int, sortAsc bool) ([]*model.AccessToken, error) {
	order := `"id" DESC`
	if sortAsc {
		order = `"id" ASC`
	}
	q := r.db.
		Where(`"userId" = ? AND "appId" IS NOT NULL`, userID).
		Preload("App").
		Order(order).
		Limit(limit)
	if offset > 0 {
		q = q.Offset(offset)
	}
	var tokens []*model.AccessToken
	if err := q.Find(&tokens).Error; err != nil {
		return nil, err
	}
	return tokens, nil
}

// ListByUserIDPreloadApp は /i/apps 用。Preload("App") で MiAuth app メタを
// 同時取得し、sort パラメータで本家互換の順序付けを行う。
func (r *accessTokenRepository) ListByUserIDPreloadApp(userID, sort string) ([]*model.AccessToken, error) {
	q := r.db.Where(`"userId" = ?`, userID).Preload("App")
	switch sort {
	case "+createdAt":
		q = q.Order(`"id" DESC`)
	case "-createdAt":
		q = q.Order(`"id" ASC`)
	case "+lastUsedAt":
		q = q.Order(`"lastUsedAt" DESC`)
	case "-lastUsedAt":
		q = q.Order(`"lastUsedAt" ASC`)
	default:
		// TS の default は token.id ASC (古い順)。Misskey TS 本家:
		// packages/backend/src/server/api/endpoints/i/apps.ts:88
		q = q.Order(`"id" ASC`)
	}
	var tokens []*model.AccessToken
	if err := q.Find(&tokens).Error; err != nil {
		return nil, err
	}
	return tokens, nil
}

// DeleteByID removes an access token. i/revoke-token の権限チェックは呼び出し
// 側 (handler) の責務で、ここでは id 一致のみ扱う。
func (r *accessTokenRepository) DeleteByID(id string) error {
	if !storable(id) {
		// 一致する行が無いのと同じ扱い。GORM の Delete は 0 行でも error を
		// 返さないので、ここも nil を返す (#3025)。
		return nil
	}
	return r.db.Where(`"id" = ?`, id).Delete(&model.AccessToken{}).Error
}

func (r *accessTokenRepository) TouchLastUsedAt(at map[string]time.Time) error {
	if len(at) == 0 {
		return nil
	}
	// 複数の行を 1 文で書くので、行の鍵を取る順によっては、同じ行を消している
	// トランザクション (利用者の削除のカスケードなど) と deadlock になり、相手の側が
	// 落ちうる。鍵の取れない行は待たずに飛ばす (SKIP LOCKED)。飛ばした行は再試行
	// しない。次にそのトークンが interval の後に使われたときに書き直される (使われ
	// なければ古い値のまま残る)。SKIP LOCKED があるので、id の順は deadlock の回避には
	// 要らない。並べるのは、同じ入力で同じ文になるようにするためだけ。
	ids := slices.Sorted(maps.Keys(at))
	times := make(pgarray.StringArray, len(ids))
	for i, id := range ids {
		// 時刻の配列の型が無いので、文字列で渡して SQL の側で timestamptz にする。
		times[i] = at[id].UTC().Format(time.RFC3339Nano)
	}
	// 他のプロセスが書いた新しい値を、古い観測で戻さない。
	return r.db.Exec(`UPDATE "access_token" AS t SET "lastUsedAt" = s.at
FROM (
  SELECT a."id", x.at FROM unnest(?::varchar[], ?::timestamptz[]) AS x(id, at)
  JOIN "access_token" AS a ON a."id" = x.id
  WHERE a."lastUsedAt" IS NULL OR a."lastUsedAt" < x.at
  ORDER BY a."id"
  FOR UPDATE OF a SKIP LOCKED
) AS s
WHERE t."id" = s."id"`, pgarray.StringArray(ids), times).Error
}

// accessTokenGroupSQL groups access_token by app, and by token name for the
// tokens without an app. app の行が消えていても appId でまとめる (名前は null)。
const accessTokenGroupSQL = `SELECT t."appId" AS "appId",
  CASE WHEN t."appId" IS NULL THEN t."name" ELSE a."name" END AS "name",
  count(*) AS "tokens", count(DISTINCT t."userId") AS "users", max(t."lastUsedAt") AS "lastUsedAt"
FROM "access_token" AS t LEFT JOIN "app" AS a ON a."id" = t."appId"
GROUP BY 1, 2`

func (r *accessTokenRepository) SummarizeByApp(limit int) ([]AccessTokenAppGroup, int64, int64, error) {
	var rows []struct {
		model.AccessTokenAppGroup
		TotalGroups int64 `gorm:"column:totalGroups"`
		TotalTokens int64 `gorm:"column:totalTokens"`
	}
	// 全体の数は window 関数で同じ文の中で数える。別の文で数えると、間に発行や削除が
	// あったときに、一覧と全体の数がずれる (window は LIMIT より前に評価される)。
	err := r.db.Raw(`SELECT g.*, count(*) OVER () AS "totalGroups", sum(g."tokens") OVER () AS "totalTokens"
FROM (`+accessTokenGroupSQL+`) AS g
ORDER BY g."tokens" DESC, g."name" NULLS LAST, g."appId" NULLS LAST
LIMIT ?`, limit).Scan(&rows).Error
	if err != nil {
		return nil, 0, 0, err
	}
	groups := make([]AccessTokenAppGroup, 0, len(rows))
	var totalGroups, totalTokens int64
	for _, row := range rows {
		groups = append(groups, row.AccessTokenAppGroup)
		totalGroups, totalTokens = row.TotalGroups, row.TotalTokens
	}
	return groups, totalGroups, totalTokens, nil
}

func (r *accessTokenRepository) ListAdminScoped(limit int, untilID string) ([]*model.AccessToken, error) {
	var tokens []*model.AccessToken
	// 権限で絞る index は無いので全件を見る。管理者が開いたときだけ走る読み出しで、
	// access_token は利用者あたり数件の表なので、そのまま読む。
	q := r.db.Preload("App").
		Where(`EXISTS (SELECT 1 FROM unnest("access_token"."permission") AS p WHERE p LIKE 'read:admin:%' OR p LIKE 'write:admin:%')`)
	if untilID != "" {
		q = q.Where(`"access_token"."id" < ?`, untilID)
	}
	err := q.Order(`"access_token"."id" DESC`).Limit(limit).Find(&tokens).Error
	return tokens, err
}
