package model

import (
	"time"

	"gorm.io/datatypes"
)

// FederationStatus controls whether a local account may participate in ActivityPub.
type FederationStatus string

const (
	FederationStatusPending FederationStatus = "pending"
	FederationStatusOff     FederationStatus = "off"
	FederationStatusOn      FederationStatus = "on"
)

// User represents the `user` table.
// Misskey互換のカラム名・型を維持する
type User struct {
	ID string `gorm:"column:id;type:varchar(32);primaryKey" json:"id"`
	// upstream が user.updatedAt を書くのは NoteCreateService.incNotesCountOfUser
	// (= ノート投稿時) の 1 箇所だけで、i/update でもプロフィール更新でも触らない。
	// GORM は `UpdatedAt` という名前の field を規約で自動更新するため、放置すると
	// 全 user 行書き込み (lastActiveDate の 5 分おき更新を含む) で bump され、
	// 意味が「最終アクセス時刻」に化けて state:'alive' フィルタや +updatedAt sort が
	// 壊れる。自動更新を切り、IncrementNotesCount で明示的に書く (#2285)。
	UpdatedAt     *time.Time `gorm:"column:updatedAt;type:timestamp with time zone;autoUpdateTime:false;autoCreateTime:false" json:"updatedAt"`
	LastFetchedAt *time.Time `gorm:"column:lastFetchedAt;type:timestamp with time zone" json:"lastFetchedAt"`
	// AccountCreatedAt はリモートの人がアカウントを作った日時 (#3465、Elythia 独自の列)。
	// ID から出る createdAt はリモートでは「このサーバーが初めて知った日時」なので、
	// actor の `published` か、Misskey 系なら相手の `/api/users/show` の
	// `createdAt` から埋める。ローカルの人と、どちらからも取れなかった人は nil。
	AccountCreatedAt *time.Time `gorm:"column:accountCreatedAt;type:timestamp with time zone" json:"accountCreatedAt"`
	LastActiveDate   *time.Time `gorm:"column:lastActiveDate;type:timestamp with time zone" json:"lastActiveDate"`
	HideOnlineStatus bool       `gorm:"column:hideOnlineStatus;default:false" json:"hideOnlineStatus"`
	Username         string     `gorm:"column:username;type:varchar(128);not null" json:"username"`
	UsernameLower    string     `gorm:"column:usernameLower;type:varchar(128);not null" json:"usernameLower"`
	// IsRoot: Misskey TS upstream の "instance root" マーカー。drop-in 互換
	// (TS で signup した最初のユーザーは isRoot=true 行を持つが mk-go の
	// rootUserId フィールドは set されていない) のため、本フィールドを読み
	// 取って role.Service.IsAdministrator が true を返すよう fallback する
	// (#785)。mk-go signup でも同時に true を書く (forward compat)。
	IsRoot                       bool           `gorm:"column:isRoot;default:false" json:"isRoot"`
	Name                         *string        `gorm:"column:name;type:varchar(128)" json:"name"`
	FollowersCount               int            `gorm:"column:followersCount;default:0" json:"followersCount"`
	FollowingCount               int            `gorm:"column:followingCount;default:0" json:"followingCount"`
	MovedToURI                   *string        `gorm:"column:movedToUri;type:varchar(512)" json:"movedToUri"`
	MovedAt                      *time.Time     `gorm:"column:movedAt;type:timestamp with time zone" json:"movedAt"`
	AlsoKnownAs                  *string        `gorm:"column:alsoKnownAs;type:text" json:"alsoKnownAs"`
	NotesCount                   int            `gorm:"column:notesCount;default:0" json:"notesCount"`
	AvatarID                     *string        `gorm:"column:avatarId;type:varchar(32)" json:"avatarId"`
	BannerID                     *string        `gorm:"column:bannerId;type:varchar(32)" json:"bannerId"`
	AvatarURL                    *string        `gorm:"column:avatarUrl;type:varchar(1024)" json:"avatarUrl"`
	BannerURL                    *string        `gorm:"column:bannerUrl;type:varchar(512)" json:"bannerUrl"`
	AvatarBlurhash               *string        `gorm:"column:avatarBlurhash;type:varchar(128)" json:"avatarBlurhash"`
	BannerBlurhash               *string        `gorm:"column:bannerBlurhash;type:varchar(128)" json:"bannerBlurhash"`
	AvatarDecorations            datatypes.JSON `gorm:"column:avatarDecorations;type:jsonb;default:'[]'" json:"avatarDecorations"`
	Tags                         StringArray    `gorm:"column:tags;type:varchar(128)[];default:'{}'" json:"tags"`
	Score                        int            `gorm:"column:score;default:0" json:"score"`
	IsSuspended                  bool           `gorm:"column:isSuspended;default:false" json:"isSuspended"`
	IsLocked                     bool           `gorm:"column:isLocked;default:false" json:"isLocked"`
	IsBot                        bool           `gorm:"column:isBot;default:false" json:"isBot"`
	IsCat                        bool           `gorm:"column:isCat;default:false" json:"isCat"`
	NoSpeakAsCat                 bool           `gorm:"column:noSpeakAsCat;default:false" json:"noSpeakAsCat"` // #4499。猫でも文章を「にゃ」化しない。否定で持つのは、Go のゼロ値と列の既定値を「今までどおり」に揃えるため (肯定で既定 true にすると GORM が false を INSERT から外す)
	IsExplorable                 bool           `gorm:"column:isExplorable;default:true" json:"isExplorable"`
	IsHibernated                 bool           `gorm:"column:isHibernated;default:false" json:"isHibernated"`
	RequireSigninToViewContents  bool           `gorm:"column:requireSigninToViewContents;default:false" json:"requireSigninToViewContents"`
	MakeNotesFollowersOnlyBefore *int           `gorm:"column:makeNotesFollowersOnlyBefore" json:"makeNotesFollowersOnlyBefore"`
	MakeNotesHiddenBefore        *int           `gorm:"column:makeNotesHiddenBefore" json:"makeNotesHiddenBefore"`
	IsDeleted                    bool           `gorm:"column:isDeleted;default:false" json:"isDeleted"`
	Emojis                       StringArray    `gorm:"column:emojis;type:varchar(128)[];default:'{}'" json:"emojis"`
	ChatScope                    string         `gorm:"column:chatScope;type:varchar(128);default:'mutual'" json:"chatScope"`
	Host                         *string        `gorm:"column:host;type:varchar(128)" json:"host"`
	Inbox                        *string        `gorm:"column:inbox;type:varchar(512)" json:"inbox"`
	SharedInbox                  *string        `gorm:"column:sharedInbox;type:varchar(512)" json:"sharedInbox"`
	Featured                     *string        `gorm:"column:featured;type:varchar(512)" json:"featured"`
	URI                          *string        `gorm:"column:uri;type:varchar(512)" json:"uri"`
	FollowersURI                 *string        `gorm:"column:followersUri;type:varchar(512)" json:"followersUri"`
	Token                        *string        `gorm:"column:token;type:char(16)" json:"-"`
	// ManagedByPlugin is the name of the plugin that manages this account, or
	// nil for an ordinary account (#3468).
	//
	// 埋まっているアカウントには、どの経路からもログインできない。ネイティブ
	// トークンはプラグインのプロセス内の呼び出し (AsUser) でだけ受け付ける。
	// Elythia 独自の列 (migration 000118)。
	ManagedByPlugin              *string          `gorm:"column:managedByPlugin;type:varchar(32)" json:"managedByPlugin,omitempty"`
	FederationStatus             FederationStatus `gorm:"column:federationStatus;type:varchar(16);not null;default:'on'" json:"-"`
	FederationEnabledAt          *time.Time       `gorm:"column:federationEnabledAt;type:timestamp with time zone" json:"-"`
	FirstExternalReferenceAt     *time.Time       `gorm:"column:firstExternalReferenceAt;type:timestamp with time zone" json:"-"`
	FirstExternalReferenceReason *string          `gorm:"column:firstExternalReferenceReason;type:varchar(32)" json:"-"`
	FirstExternalReferenceHost   *string          `gorm:"column:firstExternalReferenceHost;type:varchar(255)" json:"-"`

	// Relations
	Avatar *DriveFile `gorm:"foreignKey:AvatarID" json:"avatar,omitempty"`
	Banner *DriveFile `gorm:"foreignKey:BannerID" json:"banner,omitempty"`
}

func (User) TableName() string { return "user" }

// IsPluginManaged reports whether a plugin manages this account (#3468).
//
// 列が NULL でなければ、空文字でも管理するアカウントとして扱う。本体は空文字を
// 書かないが、手で UPDATE した行でログインの拒否が外れる向きには倒さない。
// 判定はここ 1 箇所に集める (経路ごとに書くと、1 つだけ条件がずれる)。
func (u *User) IsPluginManaged() bool {
	return u != nil && u.ManagedByPlugin != nil
}

// IsLocal returns true if the user is a local user.
func (u *User) IsLocal() bool {
	return u.Host == nil || *u.Host == ""
}

// HiddenFromNonModerators reports whether a profile lookup must treat the user
// as missing for a viewer who is not a moderator: suspended users, and local
// users who deleted their account (users/show, ap/show, the user embed).
//
// 退会したローカルの利用者は、canPurgeAccount が false なら行が残る (#3207)。
// 経路ごとに条件を書くと 1 つだけずれるので、判定はここ 1 箇所に集める。
func (u *User) HiddenFromNonModerators() bool {
	return u.IsSuspended || (u.IsDeleted && u.IsLocal())
}

// UserListFilter holds filter/sort/pagination for admin/show-users.
type UserListFilter struct {
	State    string // "all", "admin", "moderator", "suspended", "alive"
	Origin   string // "local", "remote", "combined"
	Hostname string // if non-empty, restricts to a specific remote host
	Username string // if non-empty, usernameLower prefix LIKE filter
	Sort     string // "+createdAt", "-createdAt", "+updatedAt", "-updatedAt", etc.
	Limit    int
	Offset   int
	// Cursor pagination (federation/users 等の makePaginationQuery 互換、#1732)。
	// 非空のときは Sort/Offset を無視して id cursor で絞る。sinceID のみ指定時は
	// id ASC、それ以外は id DESC。
	SinceID string
	UntilID string
	// ExplorableOnly は public /users endpoint 用の base filter。true のとき
	// isExplorable = TRUE AND isSuspended = FALSE で絞る (upstream users.ts、#1957-b)。
	ExplorableOnly bool
	// ExcludeRelatedTo が非空のとき、その viewer が mute / block している user、
	// および viewer を block している user を除外する (upstream
	// generateMutedUserQueryForUsers / generateBlockQueryForUsers、#1957-b)。
	ExcludeRelatedTo string
	// UpdatedAtSortNonNull が true のとき、+updatedAt/-updatedAt sort で
	// updatedAt IS NOT NULL を強制する (upstream public users.ts、#1975)。
	// admin/show-users は NULLS LAST/FIRST で NULL を保持するため false のまま。
	UpdatedAtSortNonNull bool
}

// MaxUserEmojis is how many custom emoji names user.emojis holds (the emojis
// of the name, the description and the profile fields).
const MaxUserEmojis = 128

// Profile field limits, counted in runes (upstream counts code points).
const (
	ProfileFieldNameMaxLength  = 256
	ProfileFieldValueMaxLength = 1500
)
