package server

import (
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/repository"
)

// repos holds the repositories setupRoutes uses (#3684).
//
// Each field is built once by buildRepos and shared by every consumer that
// setupRoutes wires. Fields are named after the local variables setupRoutes
// has always used, without the Repo suffix. Repositories that setupRoutes
// builds in place for a single consumer (for example the relay repository)
// are not listed here.
//
// One repository type has one field. The plain repositories hold only the DB
// handle (and the relation cache; ipLookupLog also holds a constant statement
// timeout), so sharing one instance among consumers behaves the same as
// building one per consumer. The exceptions are three consumers that still
// build their own UserPending, IPLookupLog and AbuseReport repository,
// because gates match those construction expressions verbatim
// (docs/architecture.md 4.2). The cached wrappers (cachedMeta, emoji,
// cachedAntenna, and user, which is s.userRepo) keep state and must stay
// single instances: their invalidation hooks and cross-process subscribers
// are wired to these exact values.
type repos struct {
	user                 repository.UserRepository
	localFederation      repository.LocalFederationRepository
	note                 repository.NoteRepository
	cachedMeta           *repository.CachedMetaRepository
	poll                 repository.PollRepository
	following            repository.FollowingRepository
	followRequest        repository.FollowRequestRepository
	userRelation         repository.UserRelationReader
	pining               repository.UserNotePiningRepository
	reaction             repository.NoteReactionRepository
	emoji                *repository.CachedEmojiRepository
	blocking             repository.BlockingRepository
	muting               repository.MutingRepository
	renoteMuting         repository.RenoteMutingRepository
	pollVote             repository.PollVoteRepository
	driveFile            repository.DriveFileRepository
	driveFolder          repository.DriveFolderRepository
	keypair              repository.UserKeypairRepository
	keypairExtra         repository.UserKeypairExtraRepository
	suspensionOrigin     repository.UserSuspensionOriginRepository
	instance             *repository.CachedInstanceRepository
	channel              repository.ChannelRepository
	channelFollowing     repository.ChannelFollowingRepository
	cachedAntenna        *repository.CachedAntennaRepository
	cachedWebhook        *repository.CachedWebhookRepository
	clip                 repository.ClipRepository
	clipNote             repository.ClipNoteRepository
	page                 repository.PageRepository
	pageLike             repository.PageLikeRepository
	flash                repository.FlashRepository
	flashLike            repository.FlashLikeRepository
	role                 repository.RoleRepository
	roleAssignment       repository.RoleAssignmentRepository
	swSub                repository.SwSubscriptionRepository
	noteFavorite         repository.NoteFavoriteRepository
	noteThreadMuting     repository.NoteThreadMutingRepository
	userList             repository.UserListRepository
	webhook              repository.WebhookRepository
	systemWebhook        repository.SystemWebhookRepository
	reversi              repository.ReversiRepository
	userIP               repository.UserIPRepository
	chat                 repository.ChatRepository
	channelFavorite      repository.ChannelFavoriteRepository
	channelMuting        repository.ChannelMutingRepository
	clipFavorite         repository.ClipFavoriteRepository
	userListFavorite     repository.UserListFavoriteRepository
	retention            repository.RetentionAggregationRepository
	promoRead            repository.PromoReadRepository
	hashtag              repository.HashtagRepository
	antennaUnread        repository.AntennaUnreadRepository
	chunkedUploadSession repository.ChunkedUploadSessionRepository
	publickey            repository.UserPublickeyRepository
	goneInstance         *repository.GoneInstanceRepository
	userPending          repository.UserPendingRepository
	signupTicket         repository.RegistrationTicketRepository
	usedUsername         repository.UsedUsernameRepository
	signin               repository.SigninRepository
	noteDraft            repository.NoteDraftRepository
	avatarDecoration     repository.AvatarDecorationRepository
	announcement         repository.AnnouncementRepository
	modLog               repository.ModerationLogRepository
	recipient            repository.AbuseReportNotificationRecipientRepository
	ipLookupLog          repository.IPLookupLogRepository
	systemAccount        repository.SystemAccountRepository
	noteUnread           repository.NoteUnreadRepository
	emojiApplication     repository.EmojiApplicationRepository
	signupApplication    repository.SignupApplicationRepository
	fedRule              *repository.FederationRuleRepository
	sigCap               repository.InstanceSignatureCapabilityRepository
	quoteAuthorization   *repository.NoteQuoteAuthorizationRepository
	resetReq             repository.PasswordResetRequestRepository
	userSecurityKey      repository.UserSecurityKeyRepository
	registry             repository.RegistryRepository
	bubbleVersusRecord   repository.BubbleVersusRepository
	abuseReport          repository.AbuseReportRepository
	authSession          repository.AuthSessionRepository
	bubbleGame           repository.BubbleGameRepository
	userMemo             repository.UserMemoRepository
	gallery              repository.GalleryRepository
	accessToken          repository.AccessTokenRepository
	publickeyExtra       repository.UserPublickeyExtraRepository
	// streamRelations はストリーミングの接続が持つ関係の一覧を読む (#4644)。
	streamRelations streamRelationRepos
	// streamSubscriptions はストリーミングの購読を受け付けるかの確認に使う (#4648)。
	streamSubscriptions streamSubscriptionRepos
	// ad は有効な広告をプロセスに持つ (#4276)。無効化の hook と購読はこの値に繋ぐ。
	ad *repository.CachedAdRepository
}

// streamRelationRepos are the repositories a streaming connection reads its
// relation snapshots through (#4644). They read the primary.
//
// 接続中の一覧は、関係が変わった直後の通知 (stream.RelationReloadTopic) でだけ
// 読み直す。その読み直しが遅れたレプリカへ行くと、変更前の一覧が、次に関係が
// 変わるか接続し直すまで残る。要求ごとに読む API は、古いのが複製の遅れの間だけ
// なので、レプリカのままにする。
type streamRelationRepos struct {
	following     repository.FollowingRepository
	muting        repository.MutingRepository
	blocking      repository.BlockingRepository
	renoteMuting  repository.RenoteMutingRepository
	channelMuting repository.ChannelMutingRepository
}

func newStreamRelationRepos(db *gorm.DB, relationCache *repository.RelationCache) streamRelationRepos {
	primary := repository.OnPrimary(db)
	return streamRelationRepos{
		following:     repository.NewFollowingRepositoryWithRelationCache(primary, relationCache),
		muting:        repository.NewMutingRepositoryWithRelationCache(primary, relationCache),
		blocking:      repository.NewBlockingRepositoryWithRelationCache(primary, relationCache),
		renoteMuting:  repository.NewRenoteMutingRepositoryWithRelationCache(primary, relationCache),
		channelMuting: repository.NewChannelMutingRepositoryWithRelationCache(primary, relationCache),
	}
}

// streamSubscriptionRepos are the repositories the streaming channels and
// subNote read to decide whether to accept a subscription (#4648). They read
// the primary.
//
// 購読を断ってもクライアントには伝わらず、クライアントも試し直さない。遅れたレプリカを
// 読んで、作ったばかりの行を「無い」と判断すると、レプリカが追いついた後も、画面を開き
// 直すか接続し直すまで何も届かない。userLists は、購読の間ずっと持つメンバーごとの
// withReplies もここから読む。
type streamSubscriptionRepos struct {
	antennas  repository.AntennaRepository
	clips     repository.ClipRepository
	userLists repository.UserListRepository
	chat      repository.ChatRepository
	notes     repository.NoteRepository
	following repository.FollowingRepository
}

func newStreamSubscriptionRepos(db *gorm.DB) streamSubscriptionRepos {
	primary := repository.OnPrimary(db)
	return streamSubscriptionRepos{
		antennas:  repository.NewAntennaRepository(primary),
		clips:     repository.NewClipRepository(primary),
		userLists: repository.NewUserListRepository(primary),
		chat:      repository.NewChatRepository(primary),
		notes:     repository.NewNoteRepository(primary),
		following: repository.NewFollowingRepository(primary),
	}
}

// buildRepos constructs the repositories of one server generation.
//
// Every constructor here only builds a struct (no DB / Redis access, no
// goroutine, no shutdown hook), so calling it before the statements that do
// touch the DB at startup (EnsureInitial, NormalizePrivateKeysToPKCS8,
// RecomputeFollowCounts) does not change what the server sends to the DB.
func (s *Server) buildRepos() repos {
	// userRepo は server.New で構築した CachedUserRepository を再利用する。
	// auth middleware と service 層が同じ cache を共有することで mutation
	// 時の invalidate が両方に反映される (#300 3-3)。
	userRepo := s.userRepo
	localFederationRepo := repository.NewCachedLocalFederationRepository(repository.NewLocalFederationRepository(s.db), s.userCache)
	noteRepo := repository.NewNoteRepository(s.db)
	if _, ok := noteRepo.(repository.NotePrimaryReader); !ok {
		panic("repository.NewNoteRepository must implement NotePrimaryReader")
	}
	// cross-worker cache invalidation (#1740) のため concrete *CachedMetaRepository
	// を保持する。internal event bus との配線は setupRoutes の stream の節 (metaUpdated の購読) で行う。
	cachedMeta := repository.NewCachedMetaRepositoryWithTTL(repository.NewMetaRepository(s.db), repository.MetaCacheTTL)
	// 中継 Worker を管理者が止めたか (#4358) は、外向きの経路がこの meta から読む。
	s.outboundMeta = cachedMeta
	pollRepo := repository.NewPollRepository(s.db)
	// 関係の repository は書き込みのたびに relationCache を捨てる (#3607)。
	// **ここと newStreamRelationRepos 以外で関係の repository を作らない。** キャッシュを渡さずに作った
	// repository から書くと、そのプロセスのキャッシュが捨てられない。
	followingRepo := repository.NewFollowingRepositoryWithRelationCache(s.db, s.relationCache)
	followRequestRepo := repository.NewFollowRequestRepository(s.db)
	// users/show などの関係を 1 文で引く (#3608)。userrelation.Repos を組む箇所すべてに渡す。
	userRelationRepo := repository.NewUserRelationRepository(s.db)
	piningRepo := repository.NewUserNotePiningRepository(s.db)
	reactionRepo := repository.NewNoteReactionRepository(s.db)
	// emoji の ListLocal はタイムライン描画ごとに毎回フルスキャンしていた
	// hot path だが、絵文字テーブルの mutation は admin 経由のみで頻度が低い。
	// 5 分 TTL の in-memory cache + mutation 時 invalidate で DB 負荷を消す
	// (#300 3-6)。ノートを詰めるときの (name, host) → URL の解決も、同じ
	// wrapper の cache でページをまたいで使い回す (#3383、他プロセスへの
	// invalidation の配線は internalPubSub の emojiCacheInvalidated)。
	emojiRepo := repository.NewCachedEmojiRepository(repository.NewEmojiRepository(s.db))
	blockingRepo := repository.NewBlockingRepositoryWithRelationCache(s.db, s.relationCache)
	mutingRepo := repository.NewMutingRepositoryWithRelationCache(s.db, s.relationCache)
	renoteMutingRepo := repository.NewRenoteMutingRepositoryWithRelationCache(s.db, s.relationCache)
	pollVoteRepo := repository.NewPollVoteRepository(s.db)
	driveFileRepo := repository.NewDriveFileRepository(s.db)
	driveFolderRepo := repository.NewDriveFolderRepository(s.db)
	keypairRepo := repository.NewUserKeypairRepository(s.db)
	keypairExtraRepo := repository.NewUserKeypairExtraRepository(s.db)
	// 凍結の由来 (local / remote)。モデレーターの判断をリモートに巻き戻させない (#2973)。
	suspensionOriginRepo := repository.NewUserSuspensionOriginRepository(s.db)
	// 投稿と利用者に添えるインスタンスの表示用の値を、短い間だけ覚える。ほかの
	// 読み取りは素通しする。
	instanceRepo := repository.NewCachedInstanceRepository(repository.NewInstanceRepository(s.db))
	channelRepo := repository.NewChannelRepository(s.db)
	channelFollowingRepo := repository.NewChannelFollowingRepositoryWithRelationCache(s.db, s.relationCache)
	// antenna は inbound note 1 件ごとに ListAllActive が引かれる (#2752)。
	// プロセス内キャッシュを挟み、書き込みで invalidate する。cross-worker の
	// 伝播は setupRoutes の internal:antennaUpdated (meta と同じ形)。
	cachedAntenna := repository.NewCachedAntennaRepository(repository.NewAntennaRepository(s.db))
	clipRepo := repository.NewClipRepository(s.db)
	clipNoteRepo := repository.NewClipNoteRepository(s.db)
	pageRepo := repository.NewPageRepository(s.db)
	pageLikeRepo := repository.NewPageLikeRepository(s.db)
	flashRepo := repository.NewFlashRepository(s.db)
	flashLikeRepo := repository.NewFlashLikeRepository(s.db)
	roleRepo := repository.NewRoleRepository(s.db)
	roleAssignmentRepo := repository.NewRoleAssignmentRepository(s.db)
	swSubRepo := repository.NewSwSubscriptionRepository(s.db)
	noteFavoriteRepo := repository.NewNoteFavoriteRepository(s.db)
	noteThreadMutingRepo := repository.NewNoteThreadMutingRepository(s.db)
	userListRepo := repository.NewUserListRepository(s.db)
	// 有効な webhook をプロセスの中に持つ (#4218)。ノートやリアクションのたびに受け手
	// ごとに引かれ、ほとんどが空を返すクエリになるため。
	cachedWebhook := repository.NewCachedWebhookRepositoryFromDB(s.db)
	var webhookRepo repository.WebhookRepository = cachedWebhook
	systemWebhookRepo := repository.NewSystemWebhookRepository(s.db)
	reversiRepo := repository.NewReversiRepository(s.db)
	// userIPRepo は signin handler (Phase 6) と clean cron processor (#1563)
	// の双方で使うため、他 repo と同じ早い段階で構築する。
	userIPRepo := repository.NewUserIPRepository(s.db)
	chatRepo := repository.NewChatRepository(s.db)
	channelFavoriteRepo := repository.NewChannelFavoriteRepository(s.db)
	channelMutingRepo := repository.NewChannelMutingRepositoryWithRelationCache(s.db, s.relationCache)
	clipFavoriteRepo := repository.NewClipFavoriteRepository(s.db)
	userListFavoriteRepo := repository.NewUserListFavoriteRepository(s.db)
	retentionRepo := repository.NewRetentionAggregationRepository(s.db)
	promoReadRepo := repository.NewPromoReadRepository(s.db)
	hashtagRepo := repository.NewHashtagRepository(s.db)
	// 以下は受け手 (service / handler) より後で作り、後から setter で入れていたもの
	// (#3676)。repository は作っても DB に触らないので、ここで先に作る。
	antennaUnreadRepo := repository.NewAntennaUnreadRepository(s.db)
	chunkedUploadSessionRepo := repository.NewChunkedUploadSessionRepository(s.db)
	publickeyRepo := repository.NewUserPublickeyRepository(s.db)
	goneInstanceRepo := repository.NewGoneInstanceRepository(s.db)
	userPendingRepo := repository.NewUserPendingRepository(s.db)
	signupTicketRepo := repository.NewRegistrationTicketRepository(s.db)
	usedUsernameRepo := repository.NewUsedUsernameRepository(s.db)
	signinRepo := repository.NewSigninRepository(s.db)
	noteDraftRepo := repository.NewNoteDraftRepository(s.db)
	avatarDecorationRepo := repository.NewAvatarDecorationRepository(s.db)
	announcementRepo := repository.NewAnnouncementRepository(s.db)
	modLogRepo := repository.NewModerationLogRepository(s.db)
	recipientRepo := repository.NewAbuseReportNotificationRecipientRepository(s.db)
	ipLookupLogRepo := repository.NewIPLookupLogRepository(s.db)
	// system account の行。accountMover (proxy account の user id)、
	// newProxyAccountNames (username)、coresystemaccount の service が共有する。
	systemAccountRepo := repository.NewSystemAccountRepository(s.db)
	// 以下は setupRoutes の中で、使う場所の近くで作っていたもの (#3684 でここへ移した)。
	noteUnreadRepo := repository.NewNoteUnreadRepository(s.db)
	emojiApplicationRepo := repository.NewEmojiApplicationRepository(s.db)
	signupApplicationRepo := repository.NewSignupApplicationRepository(s.db)
	fedRuleRepo := repository.NewFederationRuleRepository(s.db)
	sigCapRepo := repository.NewInstanceSignatureCapabilityRepository(s.db)
	quoteAuthorizationRepo := repository.NewNoteQuoteAuthorizationRepository(s.db)
	resetReqRepo := repository.NewPasswordResetRequestRepository(s.db)
	userSecurityKeyRepo := repository.NewUserSecurityKeyRepository(s.db)
	registryRepo := repository.NewRegistryRepository(s.db)
	bubbleVersusRecordRepo := repository.NewBubbleVersusRepository(s.db)
	abuseReportRepo := repository.NewAbuseReportRepository(s.db)
	authSessionRepo := repository.NewAuthSessionRepository(s.db)
	bubbleGameRepo := repository.NewBubbleGameRepository(s.db)
	userMemoRepo := repository.NewUserMemoRepository(s.db)
	galleryRepo := repository.NewGalleryRepository(s.db)
	accessTokenRepo := repository.NewAccessTokenRepository(s.db)
	publickeyExtraRepo := repository.NewUserPublickeyExtraRepository(s.db)
	adRepo := repository.NewCachedAdRepositoryFromDB(s.db)

	return repos{
		user:                 userRepo,
		localFederation:      localFederationRepo,
		note:                 noteRepo,
		cachedMeta:           cachedMeta,
		poll:                 pollRepo,
		following:            followingRepo,
		followRequest:        followRequestRepo,
		userRelation:         userRelationRepo,
		pining:               piningRepo,
		reaction:             reactionRepo,
		emoji:                emojiRepo,
		blocking:             blockingRepo,
		muting:               mutingRepo,
		renoteMuting:         renoteMutingRepo,
		pollVote:             pollVoteRepo,
		driveFile:            driveFileRepo,
		driveFolder:          driveFolderRepo,
		keypair:              keypairRepo,
		keypairExtra:         keypairExtraRepo,
		suspensionOrigin:     suspensionOriginRepo,
		instance:             instanceRepo,
		channel:              channelRepo,
		channelFollowing:     channelFollowingRepo,
		cachedAntenna:        cachedAntenna,
		cachedWebhook:        cachedWebhook,
		clip:                 clipRepo,
		clipNote:             clipNoteRepo,
		page:                 pageRepo,
		pageLike:             pageLikeRepo,
		flash:                flashRepo,
		flashLike:            flashLikeRepo,
		role:                 roleRepo,
		roleAssignment:       roleAssignmentRepo,
		swSub:                swSubRepo,
		noteFavorite:         noteFavoriteRepo,
		noteThreadMuting:     noteThreadMutingRepo,
		userList:             userListRepo,
		webhook:              webhookRepo,
		systemWebhook:        systemWebhookRepo,
		reversi:              reversiRepo,
		userIP:               userIPRepo,
		chat:                 chatRepo,
		channelFavorite:      channelFavoriteRepo,
		channelMuting:        channelMutingRepo,
		clipFavorite:         clipFavoriteRepo,
		userListFavorite:     userListFavoriteRepo,
		retention:            retentionRepo,
		promoRead:            promoReadRepo,
		hashtag:              hashtagRepo,
		antennaUnread:        antennaUnreadRepo,
		chunkedUploadSession: chunkedUploadSessionRepo,
		publickey:            publickeyRepo,
		goneInstance:         goneInstanceRepo,
		userPending:          userPendingRepo,
		signupTicket:         signupTicketRepo,
		usedUsername:         usedUsernameRepo,
		signin:               signinRepo,
		noteDraft:            noteDraftRepo,
		avatarDecoration:     avatarDecorationRepo,
		announcement:         announcementRepo,
		modLog:               modLogRepo,
		recipient:            recipientRepo,
		ipLookupLog:          ipLookupLogRepo,
		systemAccount:        systemAccountRepo,
		noteUnread:           noteUnreadRepo,
		emojiApplication:     emojiApplicationRepo,
		signupApplication:    signupApplicationRepo,
		fedRule:              fedRuleRepo,
		sigCap:               sigCapRepo,
		quoteAuthorization:   quoteAuthorizationRepo,
		resetReq:             resetReqRepo,
		userSecurityKey:      userSecurityKeyRepo,
		registry:             registryRepo,
		bubbleVersusRecord:   bubbleVersusRecordRepo,
		abuseReport:          abuseReportRepo,
		authSession:          authSessionRepo,
		bubbleGame:           bubbleGameRepo,
		userMemo:             userMemoRepo,
		gallery:              galleryRepo,
		accessToken:          accessTokenRepo,
		publickeyExtra:       publickeyExtraRepo,
		streamRelations:      newStreamRelationRepos(s.db, s.relationCache),
		streamSubscriptions:  newStreamSubscriptionRepos(s.db),
		ad:                   adRepo,
	}
}
