package federation

import (
	"context"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/elythia-network/elythia/internal/model"
)

// featuredOnViewInterval is how long one remote user's featured collection is
// not fetched again for a profile view. Same as DefaultActorTTL, the interval
// the resolver refetches the pins of a followed actor at.
const featuredOnViewInterval = 24 * time.Hour

// featuredOnViewWorkers caps the featured fetches profile views run at once.
const featuredOnViewWorkers = 4

// featuredOnViewKeyPrefix is the Redis key prefix of the per-user interval.
const featuredOnViewKeyPrefix = "mk:featured:onview:"

// FeaturedOnView fetches the featured collection of a remote user no local
// user follows when someone opens their profile (#4436).
//
// 関係の無い投稿を取り込まない設定が有効なあいだ、actor の解決はフォローされていない
// 人のピン留めを取りに行かない (送り付けの actor のピン留めを入れないため)。acct で
// 開いた users/show が 24 時間を過ぎた人を取り直しても、同じ理由で飛ばす。これが無いと
// フォローされていない人のプロフィールではピン留めが出ないか、古いまま残る。
type FeaturedOnView struct {
	resolver *Resolver
	rdb      redis.Cmdable
	sem      chan struct{}
	interval time.Duration
	// run starts the fetch in the server generation's group. Tests replace it to
	// run synchronously.
	run func(func())
}

// NewFeaturedOnView returns a FeaturedOnView fetching through resolver, with
// the per-user interval kept in rdb. Either being nil returns nil, which
// fetches nothing.
func NewFeaturedOnView(resolver *Resolver, rdb redis.Cmdable) *FeaturedOnView {
	if resolver == nil || rdb == nil {
		return nil
	}
	return &FeaturedOnView{
		resolver: resolver,
		rdb:      rdb,
		sem:      make(chan struct{}, featuredOnViewWorkers),
		interval: featuredOnViewInterval,
		// 世代の箱で動かす (#3661)。素の goroutine だと、世代を止めた後も取り込みが
		// 閉じた DB へ書きに行き、panic がプロセスを落とす。止めた後は走らないので、
		// 取った枠は返らないが、その世代はもう受け付けない。
		run: func(f func()) { safeGoFedHook(resolver.background, f) },
	}
}

// Request fetches u's featured collection in the background when u is a
// remote user and the setting that keeps unrelated notes out is on, at most
// once per interval per user.
//
// 取りに行くかどうかの判定と取得は、応答を待たせない。混んでいたら (同時の取得が上限)
// 何もしない。間隔の鍵は取得を始める前に置くので、取得に失敗しても次は interval の後に
// なる (相手が落ちているあいだ、開くたびに取りに行かない)。
func (f *FeaturedOnView) Request(u *model.User) {
	if f == nil || u == nil || u.Host == nil || u.Featured == nil || *u.Featured == "" {
		return
	}
	// 設定が無効なら、解決の側がいつも取りに行く。
	//
	// **フォローされている人も取りに行く。** 解決の側がフォローされている人のピン留めを
	// 取りに行くのは actor を取り直すとき (TTL の後) だけなので、フォローされていない
	// うちに取り込まれた人をフォローした直後は、ピン留めが出ないままになる。開いたときに
	// 埋めれば、その空白が見えない。フォローの照会を閲覧のたびに流さずに済む。
	if p := f.resolver.unrelatedNotes; p == nil || !p.RejectUnrelatedNotes() {
		return
	}
	select {
	case f.sem <- struct{}{}:
	default:
		return
	}
	f.run(func() {
		defer func() { <-f.sem }()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		first, err := f.rdb.SetNX(ctx, featuredOnViewKeyPrefix+u.ID, "1", f.interval).Result()
		cancel()
		if err != nil {
			// 鍵を置けないときは取りに行かない。開くたびに相手へ要求が出るのを避ける。
			slog.Warn("federation: cannot record the featured fetch interval, skipping", "userId", u.ID, "err", err)
			return
		}
		if !first {
			return
		}
		f.resolver.importFeatured(u, nil)
	})
}
