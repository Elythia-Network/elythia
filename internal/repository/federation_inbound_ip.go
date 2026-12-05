package repository

import (
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/pgarray"
	"gorm.io/gorm"
)

// FederationInboundIPObservation is one (host, IP) pair seen during a flush
// window: when it was first and last seen in the window and how many times.
type FederationInboundIPObservation struct {
	IP        string
	FirstSeen time.Time
	LastSeen  time.Time
	Count     int64
}

// FederationInboundIPRepository stores the source IPs remote servers
// delivered from (#4339).
type FederationInboundIPRepository interface {
	// RecordInboundIPs adds the observations of host: a new pair is inserted,
	// a known pair gets the later lastSeenAt, the earlier firstSeenAt and the
	// counts added.
	RecordInboundIPs(host string, observations []FederationInboundIPObservation) error
	// ListByHost returns the IPs host delivered from, most recently seen first.
	ListByHost(host string, limit int) ([]model.FederationInboundIP, error)
	// ListByIP returns the hosts that delivered from ip, most recently seen first.
	ListByIP(ip string, limit int) ([]model.FederationInboundIP, error)
	// ListByPrefix returns the pairs whose IP falls in the CIDR range prefix,
	// most recently seen first (#4340).
	ListByPrefix(prefix string, limit int) ([]model.FederationInboundIP, error)
	// DeleteLastSeenBefore deletes the pairs not seen since t.
	DeleteLastSeenBefore(t time.Time) (int64, error)
}

type federationInboundIPRepository struct {
	db *gorm.DB
}

// NewFederationInboundIPRepository creates a FederationInboundIPRepository.
func NewFederationInboundIPRepository(db *gorm.DB) FederationInboundIPRepository {
	return &federationInboundIPRepository{db: db}
}

func (r *federationInboundIPRepository) RecordInboundIPs(host string, observations []FederationInboundIPObservation) error {
	if host == "" || len(observations) == 0 {
		return nil
	}
	rows := make([]model.FederationInboundIP, 0, len(observations))
	for _, o := range observations {
		if o.IP == "" || o.Count <= 0 {
			continue
		}
		rows = append(rows, model.FederationInboundIP{
			Host: host, IP: o.IP, FirstSeenAt: o.FirstSeen, LastSeenAt: o.LastSeen, Count: o.Count,
		})
	}
	if len(rows) == 0 {
		return nil
	}
	ips := make(pgarray.StringArray, len(rows))
	firsts := make(pgarray.StringArray, len(rows))
	lasts := make(pgarray.StringArray, len(rows))
	counts := make(pgarray.Int64Array, len(rows))
	for i, row := range rows {
		// 時刻の配列の型が無いので、文字列で渡して SQL の側で timestamptz にする。
		ips[i], counts[i] = row.IP, row.Count
		firsts[i] = row.FirstSeenAt.UTC().Format(time.RFC3339Nano)
		lasts[i] = row.LastSeenAt.UTC().Format(time.RFC3339Nano)
	}
	// 1 文でまとめて書く。窓の中で同じ組は 1 つにまとめてあるので、ON CONFLICT が
	// 同じ行に 2 度当たることは無い。時刻は比べて、古い観測で新しい値を戻さない。
	return r.db.Exec(`INSERT INTO "federation_inbound_ip" AS f ("host", "ip", "firstSeenAt", "lastSeenAt", "count")
SELECT ?, x.ip, x.first, x.last, x.n FROM unnest(?::varchar[], ?::timestamptz[], ?::timestamptz[], ?::bigint[]) AS x(ip, first, last, n)
ON CONFLICT ("host", "ip") DO UPDATE SET
  "firstSeenAt" = LEAST(f."firstSeenAt", EXCLUDED."firstSeenAt"),
  "lastSeenAt" = GREATEST(f."lastSeenAt", EXCLUDED."lastSeenAt"),
  "count" = f."count" + EXCLUDED."count"`, host, ips, firsts, lasts, counts).Error
}

func (r *federationInboundIPRepository) ListByHost(host string, limit int) ([]model.FederationInboundIP, error) {
	var rows []model.FederationInboundIP
	if !storable(host) {
		return rows, nil
	}
	err := r.db.Where(`"host" = ?`, host).Order(`"lastSeenAt" DESC, "ip"`).Limit(limit).Find(&rows).Error
	return rows, err
}

func (r *federationInboundIPRepository) ListByIP(ip string, limit int) ([]model.FederationInboundIP, error) {
	var rows []model.FederationInboundIP
	if !storable(ip) {
		return rows, nil
	}
	err := r.db.Where(`"ip" = ?`, ip).Order(`"lastSeenAt" DESC, "host"`).Limit(limit).Find(&rows).Error
	return rows, err
}

func (r *federationInboundIPRepository) ListByPrefix(prefix string, limit int) ([]model.FederationInboundIP, error) {
	var rows []model.FederationInboundIP
	if !storable(prefix) {
		return rows, nil
	}
	// 記録側は ipnorm で正規化した IP しか書かないので inet へ変えられる。index は効かないが、
	// 表は 90 日分の (サーバー, IP) の組だけなので、止める前の確認の 1 回なら全部読んでよい。
	err := r.db.Where(`"ip"::inet <<= ?::cidr`, prefix).Order(`"lastSeenAt" DESC, "host", "ip"`).Limit(limit).Find(&rows).Error
	return rows, err
}

func (r *federationInboundIPRepository) DeleteLastSeenBefore(t time.Time) (int64, error) {
	res := r.db.Where(`"lastSeenAt" < ?`, t).Delete(&model.FederationInboundIP{})
	return res.RowsAffected, res.Error
}
