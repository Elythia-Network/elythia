/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import type * as Misskey from 'misskey-js';

/** Whether this account may participate in ActivityPub federation. */
export type FederationStatus = 'pending' | 'off' | 'on';

/** Current federation state and the first externally observed reference. */
export type AccountFederationState = {
	federationStatus: FederationStatus;
	federationEnabledAt: string | null;
	firstExternalReferenceAt: string | null;
	firstExternalReferenceReason: string | null;
	firstExternalReferenceHost: string | null;
	isSystemAccount: boolean;
};

/** A user DTO with Elythia's federation status. */
export type UserWithFederationStatus = Misskey.entities.UserDetailed & {
	federationStatus?: FederationStatus;
	/**
	 * Whether this cat (`isCat`) speaks as a cat (#4499). Other users carry it
	 * only when it is `false`; the user themselves always carry it.
	 */
	speakAsCat?: boolean;
};

/** A field of the signup application form (approval-based signup). */
export type SignupApplicationFormField = {
	label: string;
	type: 'text' | 'textarea';
	required: boolean;
	maxLength?: number;
};

/**
 * Elythia-specific fields that `/api/meta` adds to the upstream response.
 *
 * どれも追加の項目で、古い版のサーバーや、端末に残った古い meta では欠けうる
 * ので、すべて省略可能にしてある。
 */
export type ElythiaMetaFields = {
	/** The running Elythia version (`version` stays the compatible Misskey version). */
	mkGoVersion?: string;
	/** The short commit hash the server was built from, or an empty string. */
	mkGoCommit?: string;
	minimumUsernameLength?: number;
	approvalRequiredForSignup?: boolean;
	registrationClosed?: boolean;
	signupApplicationForm?: SignupApplicationFormField[];
	/** The server plugins whose post form options `notes/create` accepts in `pluginOptions`. */
	noteDeliveryPlugins?: string[];
	/** Present only when chunked upload is available. */
	chunkedUpload?: {
		chunkSize: number;
	};
};

/**
 * The state of a signup application (approval-based signup).
 *
 * rejected / expired / completed は終端で、再申請は別の申請になる。
 */
export type SignupApplicationStatus = 'pending' | 'approved' | 'rejected' | 'expired' | 'completed';

/** What the applicant may see about their own application. */
export type SignupApplicationView = {
	status: SignupApplicationStatus;
	createdAt: string;
	expiresAt: string;
};

/**
 * An answer to the application form, stored with the label it was asked under.
 *
 * ラベルを同梱するので、フォームの定義を後から変えても既存の申請が読める (#2570)。
 */
export type SignupApplicationAnswer = {
	label: string;
	value: string;
};

/**
 * A signup application as moderators see it.
 *
 * クレームコードは hash しか持たないので、ここにも出てこない。
 */
export type AdminSignupApplication = {
	id: string;
	status: SignupApplicationStatus;
	answers: SignupApplicationAnswer[];
	createdAt: string;
	updatedAt: string;
	expiresAt: string;
	processedById: string | null;
	processedAt: string | null;
	usedById: string | null;
};

export type EmojiApplicationStatus = 'pending' | 'approved' | 'rejected' | 'canceled';

/** `own` uploads a drive file; `remote` imports an emoji from another server. */
export type EmojiApplicationKind = 'own' | 'remote';

/**
 * Which image an applicant-side preview resolved to, and whether it did.
 *
 * URL が空かどうかで状態を推測させないために、理由を `state` で返す (#2989)。
 */
export type EmojiApplicationPreview = {
	/** Empty unless `state` is `available`. */
	url: string;
	source: 'applicationFile' | 'remoteEmoji' | 'approvedEmoji';
	state: 'available' | 'sourceGone' | 'approvedEmojiGone' | 'unknown';
};

/** Fields shared by the applicant and moderator views of an emoji application. */
type EmojiApplicationBase = {
	id: string;
	kind: EmojiApplicationKind;
	status: EmojiApplicationStatus;
	name: string;
	category: string | null;
	aliases: string[];
	license: string;
	isSensitive: boolean;
	comment: string | null;
	createdAt: string;
	processedAt: string | null;
	rejectReason?: string;
	/** The emoji created on approval. */
	emojiId?: string;
	/** Present only when `kind` is `remote`. */
	remoteHost?: string;
	/** Present only when `kind` is `remote`. */
	remoteName?: string;
};

/**
 * An emoji application as the applicant sees it.
 *
 * 審査したモデレーターは申請者に見せない。
 */
export type EmojiApplication = EmojiApplicationBase & {
	preview: EmojiApplicationPreview;
};

/** An emoji application as moderators see it. */
export type AdminEmojiApplication = EmojiApplicationBase & {
	userId: string;
	/**
	 * The image to review. An empty string means it is gone, and `null` means it
	 * could not be checked.
	 */
	url: string | null;
	fileType: string | null;
	// remoteGone / nameConflict の null を false と同一視しない。確認できていない
	// ことを隠すと、承認を押してから落ちる
	/**
	 * Present only when `kind` is `remote`. `true` means the remote emoji is gone
	 * (approval would fail), and `null` means it could not be checked.
	 */
	remoteGone?: boolean | null;
	/**
	 * Present only while pending. The local emoji that already has this name,
	 * `false` when none does, or `null` when it could not be checked.
	 */
	nameConflict?: { emojiId: string; createdAt: string | null } | false | null;
};

/** Why a past application was judged related to the one under review. */
export type EmojiApplicationMatchedBy = 'name' | 'remoteSource' | 'fileHash';

export type RelatedEmojiApplication = AdminEmojiApplication & {
	/** Every reason that matched. */
	matchedBy: EmojiApplicationMatchedBy[];
};

/** Applications broken down by status. */
export type EmojiApplicationStatusCounts = {
	total: number;
	pending: number;
	approved: number;
	rejected: number;
	canceled: number;
};

/** The usage of one rolling window of the per-user application limit. */
export type EmojiApplicationQuotaWindow = {
	period: string;
	used: number;
	/** Zero or less when the window is unlimited. */
	limit: number;
	unlimited: boolean;
	/** Present only when the window is full. */
	retryAt?: string;
};

/** The usage of the awaiting-review limit. */
export type EmojiApplicationPendingLimit = {
	used: number;
	limit: number;
	unlimited: boolean;
};

/** A manual reset of a user's application limit. */
export type EmojiApplicationQuotaReset = {
	at: string;
	byId: string;
	reason: string;
};

/**
 * How a federation rule acts: `disabled` is not evaluated, `record` only
 * records matches, and `enforce` also applies the actions.
 */
export type FederationRuleMode = 'disabled' | 'record' | 'enforce';

/** Whether a federation rule looks at incoming notes or at activities. */
export type FederationRuleTarget = 'note' | 'activity';

/**
 * The editable part of a federation rule.
 *
 * `null` の条件は「問わない」。activity のルールは投稿の中身の条件と書き換えを
 * 持てない (サーバーが弾く)。
 */
export type FederationRuleBody = {
	name: string;
	mode: FederationRuleMode;
	target: FederationRuleTarget;
	/** The evaluation order, from 0. */
	position: number;
	hosts: string[];
	activityTypes: string[];
	isBot: boolean | null;
	newWithinHours: number | null;
	patterns: string[];
	hasAttachment: boolean | null;
	tags: string[];
	reject: boolean;
	stripMedia: boolean;
	sensitive: boolean;
	unlist: boolean;
	cw: string | null;
};

export type FederationRule = FederationRuleBody & {
	id: string;
	createdAt: string;
	updatedAt: string;
	/** Matches in the last 24 hours. Always 0 in the responses of create and update. */
	hits: number;
};

/** One note or activity that matched a federation rule. */
export type FederationRuleHit = {
	ruleId: string;
	host: string;
	subject: string;
	/**
	 * The activity type as received, or `Note` / `Update` for a note (a new note
	 * or an edit).
	 */
	kind: string;
	/** Whether the actions were applied (the rule was enforced). */
	applied: boolean;
	at: string;
};

type BubbleGameModeBase = 'normal' | 'yen' | 'square' | 'sweets' | 'space';

/**
 * A bubble game mode: a shape set, optionally joined with a physics.
 *
 * 型としては misskey-bubble-game の GameMode と同じ集合にしてある (相互に代入
 * できるように)。normal × bouncy は歴史的な名前の `bouncy` で表すので、
 * `normal-bouncy` は型では通るが、サーバーの ValidGameMode とクライアントの
 * parseGameMode が実行時に弾く。
 */
export type BubbleGameMode =
	| BubbleGameModeBase
	| 'bouncy'
	| `${Exclude<BubbleGameModeBase, 'space'>}-${'bouncy' | 'friction'}`;

export type BubbleVersusStatus = 'invited' | 'accepted' | 'playing' | 'ended';

/** How a versus match ended. */
export type BubbleVersusReason = 'gameOver' | 'surrender' | 'timeUp' | 'disconnected' | 'invalidReport';

/**
 * The reason of one player's report. `opponentEnded` is sent after the
 * opponent's report ended the match, only to keep the board for the replay.
 * It never decides the outcome.
 */
export type BubbleVersusReportReason = 'gameOver' | 'surrender' | 'timeUp' | 'opponentEnded';

/** One player's reported result of a running or ended match. */
export type BubbleVersusResultSummary = {
	score: number;
	frame: number;
	reason: BubbleVersusReason | 'opponentEnded';
};

/**
 * A versus match, as its participants see it.
 *
 * 記録 (logs) は大きいので載せない。リプレイは record から引く。
 */
export type BubbleVersusMatch = {
	id: string;
	gameMode: BubbleGameMode;
	status: BubbleVersusStatus;
	/** Decided only when the match is accepted. */
	seed: string | null;
	createdAt: string;
	startAt: string | null;
	endedAt: string | null;
	winnerId: string | null;
	reason: BubbleVersusReason | null;
	user1Id: string;
	user2Id: string;
	/** `null` when the user no longer exists. */
	user1: Misskey.entities.UserLite | null;
	/** `null` when the user no longer exists. */
	user2: Misskey.entities.UserLite | null;
	user1Ready: boolean;
	user2Ready: boolean;
	user1Result: BubbleVersusResultSummary | null;
	user2Result: BubbleVersusResultSummary | null;
};

/** One player's side of a stored match record. */
export type BubbleVersusRecordResult = {
	score: number;
	frame: number;
	reason: BubbleVersusReason | 'opponentEnded';
	/** The engine version the logs were made with. `null` when the client did not send it. */
	gameVersion: number | null;
};

/**
 * A finished match as returned by `bubble-game/versus/history` and `record`.
 * `seed` and the logs are only present on `record`.
 */
export type BubbleVersusRecord = {
	id: string;
	gameMode: BubbleGameMode;
	startedAt: string;
	endedAt: string | null;
	winnerId: string | null;
	reason: BubbleVersusReason | null;
	/** Whether both players made the record public. */
	isPublic: boolean;
	user1Id: string;
	user2Id: string;
	/** `null` when the user no longer exists. */
	user1: Misskey.entities.UserLite | null;
	/** `null` when the user no longer exists. */
	user2: Misskey.entities.UserLite | null;
	user1Public: boolean;
	user2Public: boolean;
	user1Result: BubbleVersusRecordResult | null;
	user2Result: BubbleVersusRecordResult | null;
	seed?: string;
	user1Logs?: number[][] | null;
	user2Logs?: number[][] | null;
};

/**
 * A chat room as `chat/rooms/joined` returns it.
 *
 * 一覧の取得で owner を読み込んでいないので、owner (UserLite) は載らない。
 * isMuted / invitationExists は常に入れて返す。
 */
export type JoinedChatRoom = Omit<Misskey.entities.ChatRoom, 'owner' | 'isMuted' | 'invitationExists'> & {
	isMuted: boolean;
	invitationExists: boolean;
};

/**
 * The response of the legacy `signin` endpoint.
 *
 * signin-flow と違い、captcha の段は無く、passkey の段でも authRequest を返さない。
 * 2FA を完了する手段が無いので、2FA が有効な利用者は signin-flow でやり直す。
 */
export type LegacySigninResponse = {
	finished: true;
	id: string;
	/** The access token. */
	i: string;
} | {
	finished: false;
	/**
	 * `password` when no password was sent. `totp` or `passkey` when the
	 * password was correct but two-factor authentication is enabled.
	 */
	next: 'password' | 'totp' | 'passkey';
};

/**
 * Whether the caller (or, on the admin side, a user) has an exact assignment
 * of a role.
 *
 * role_assignment の行だけを見るので、conditional な role は条件を満たして
 * いても、行が無ければ assigned が false になる。判別できるように role.target を返す (#2633)。
 */
export type RoleAssignmentLookup = {
	/**
	 * Whether an active (unexpired) assignment row exists. The conditions of a
	 * conditional role are not evaluated, but a conditional role can still be
	 * `true` when a row exists (assigned manually, or left from before the role
	 * was switched to conditional).
	 */
	assigned: boolean;
	/** `null` when not assigned, or when the assignment never expires. */
	expiresAt: string | null;
	role: {
		id: string;
		target: 'manual' | 'conditional';
		isPublic: boolean;
		canEditMembersByModerator: boolean;
	};
};

export type MetaDetailed = Misskey.entities.MetaDetailed & ElythiaMetaFields;

/**
 * Elythia-specific fields that the detailed user (`users/show` and others) adds
 * to the upstream response.
 *
 * 古い版のサーバーでは欠けるので省略可能にしてある。
 */
export type ElythiaUserDetailedFields = {
	/**
	 * When a remote user created the account (ISO 8601), read from the actor's
	 * `published` or the origin server's `users/show`. Absent for local users
	 * and when unknown. `createdAt` of a remote user is when this server first
	 * saw the account.
	 */
	accountCreatedAt?: string | null;
};

export type UserDetailed = Misskey.entities.UserDetailed & ElythiaUserDetailedFields;

/**
 * Elythia-specific fields that a packed note adds to the upstream response.
 *
 * 古い版のサーバーでは欠けるので省略可能にしてある。
 */
export type ElythiaNoteFields = {
	/**
	 * When the note was last edited (ISO 8601, same format as `createdAt`).
	 * Present only on notes that have been edited.
	 */
	updatedAt?: string;
};

export type Note = Misskey.entities.Note & ElythiaNoteFields;

/**
 * The `noteUpdated` stream event Elythia sends when a note is edited (#4319).
 * The body carries only the new edit time; read the note again to get its
 * content.
 *
 * 本家の 2023.10.0-beta の `updated` ({cw, text}) と取り違えないよう、型の名前を変えてある。
 */
export type NoteEditedEvent = {
	id: Note['id'];
	type: 'edited';
	body: {
		/** The new value of the note's `updatedAt`. */
		updatedAt: string;
	};
};

/**
 * Who can see a Page (#3479). `private` Pages are visible only to the author.
 *
 * 本家の列は public / followers / specified だが、Elythia は派生版の一つに揃えて
 * 2 値に作り替えた。本家は公開範囲を選ぶ API も画面も持たない。
 */
export type PageVisibility = 'public' | 'private';

/**
 * Elythia-specific fields that a Page adds to the upstream response.
 *
 * 古い版のサーバーと本家のサーバーでは欠けるので省略可能にしてある。
 */
export type ElythiaPageFields = {
	visibility?: PageVisibility;
};

export type Page = Misskey.entities.Page & ElythiaPageFields;

/**
 * A rule that picks remote servers by the software that nodeinfo reports.
 *
 * `software` is compared without regard to case. `versionRange` is a semver
 * range (empty or `*`: every version), or `/pattern/` (`/pattern/i` to ignore
 * case) to match the version string with a regular expression.
 *
 * 形は本家の `deliverSuspendedSoftware` の要素と同じ。正規表現の書き方は Elythia 独自で、
 * 配送停止の一覧と受信を拒否する一覧 (#3362) の両方で使える。
 */
export type SuspendedSoftware = {
	software: string;
	versionRange: string;
};

/**
 * Elythia-specific fields that a federation instance adds to the upstream
 * response (`federation/show-instance`, `federation/instances`).
 *
 * 古い版のサーバーと本家のサーバーでは欠けるので省略可能にしてある。
 */
export type ElythiaFederationInstanceFields = {
	/**
	 * Whether the instance runs software that `inboxSuspendedSoftware` lists,
	 * so that activities from it are refused (#3362). `isSuspended` and
	 * `suspensionState` keep their upstream meaning (delivery only).
	 */
	isInboxSuspended?: boolean;
	/**
	 * The outbound route to the instance (#4511). `null` for viewers below
	 * moderator.
	 */
	outboundRoute?: InstanceOutboundRoute | null;
	/**
	 * The IP version used to connect to the instance (#4511). `null` for viewers
	 * below moderator.
	 */
	outboundAddressFamily?: InstanceOutboundAddressFamily | null;
};

/**
 * The outbound route to a remote server (#4511).
 *
 * - `default`: the server-wide settings (`proxies`, `workersRelay`)
 * - `direct`: neither the proxies nor the relay worker
 * - `proxy`: the server-wide settings without the relay worker
 * - `relay`: the relay worker first, for every purpose it serves
 */
export type InstanceOutboundRoute = 'default' | 'direct' | 'proxy' | 'relay';

/**
 * The IP version used to connect to a remote server (#4511). `default` follows
 * `outgoingAddressFamily`. Not used through the relay worker.
 */
export type InstanceOutboundAddressFamily = 'default' | 'ipv4' | 'ipv6' | 'prefer-ipv4' | 'prefer-ipv6';

export type FederationInstance = Misskey.entities.FederationInstance & ElythiaFederationInstanceFields;

/**
 * How a follow from an account younger than `followApprovalLocalSeconds` /
 * `followApprovalRemoteSeconds` is handled (#3466).
 *
 * - `request`: becomes a follow request with a notification (upstream behaviour, the default)
 * - `silentRequest`: becomes a follow request without a notification
 * - `silentFollow`: succeeds without a notification and is listed in `following/silent/list`
 */
export type FollowApprovalAction = 'request' | 'silentRequest' | 'silentFollow';

/**
 * Fields that the signed-in user (`i`, `i/update`, `meUpdated`) has on
 * Elythia but not in misskey-js. Absent when unset (`request`).
 *
 * 本家の e2e が MeDetailed の key の過不足を見るので、既定の request なら出さない。
 * 古い版のサーバーでも欠ける。どちらも request として読む。期間の 2 項目
 * (followApprovalLocalSeconds / followApprovalRemoteSeconds) は本家 2026.10.1 で
 * misskey-js の MeDetailed に入ったので、ここには書かない (#3809)。
 */
export type ElythiaMeDetailedFields = {
	/**
	 * How a follow from an account younger than `followApprovalLocalSeconds` /
	 * `followApprovalRemoteSeconds` is handled. Elythia-only. Elythia counts the
	 * age of a remote account from the creation time its server published when
	 * known, and from when this server first saw the account otherwise.
	 */
	followApprovalAction?: FollowApprovalAction;
	/**
	 * Whether the notes of this cat (`isCat`) are shown in cat speech. `false`
	 * keeps the ears without it (#4499). Elythia-only; always present for the
	 * user themselves. Other users carry it only when it is `false`.
	 */
	speakAsCat?: boolean;
};

export type MeDetailed = Misskey.entities.MeDetailed & ElythiaMeDetailedFields;

/** One element of `following/silent/list` (#3466). */
export type SilentFollow = {
	/** The cursor. Changes each time the same user follows again. */
	id: string;
	/** When the latest silent follow from this user happened. Null when the id cannot be read (a row made before the id method was changed). */
	createdAt: string | null;
	follower: Misskey.entities.UserLite;
};

/** The outcome of one check of `admin/self-check` or `admin/federation/check-host`. */
export type SelfCheckStatus = 'ok' | 'warn' | 'fail' | 'skip';

/** One check of `admin/self-check` or `admin/federation/check-host`. */
export type SelfCheckResult = {
	/** The check's name. The server may add checks, so this is not a closed set. */
	name: string;
	status: SelfCheckStatus;
	detail: string;
	/** How to fix it. Always present when `status` is `fail` or `warn`. */
	hint?: string;
};

/** The result of `admin/self-check`. */
export type SelfCheckReport = {
	results: SelfCheckResult[];
	/** `false` when any check failed. A warning does not make it `false`. */
	ok: boolean;
};

/** The result of `admin/federation/check-host`. */
export type RemoteCheckReport = SelfCheckReport & {
	/** The normalized host that was checked. */
	host: string;
};

/** A source IP a remote server delivered from, recorded after the delivery's signature was verified (#4339). */
export type FederationInboundIP = {
	host: string;
	ip: string;
	firstSeenAt: string;
	lastSeenAt: string;
	/** How many deliveries with a verified signature came from this pair. Retries after a processing failure count, and so do resends in the cases the replay check does not cover (blocked servers, unsupported activities). */
	count: number;
};

/** One group of access tokens in `admin/access-tokens/apps` (#3065). */
export type AccessTokenAppGroup = {
	/** null for the tokens without an app (MiAuth and OAuth), which are grouped by name. */
	appId: string | null;
	/** The app's name, or the token name for the tokens without an app. null when neither is known. */
	name: string | null;
	tokens: number;
	/** How many users hold a token of the group. */
	users: number;
	/** The latest lastUsedAt of the group's tokens. */
	lastUsedAt: string | null;
};

/** What `admin/access-tokens/apps` returns (#3065). */
export type AccessTokenAppSummary = {
	totalGroups: number;
	totalTokens: number;
	/** Most tokens first, at most 200 groups. */
	groups: AccessTokenAppGroup[];
};

/** An access token holding a read:admin:* or write:admin:* permission, in `admin/access-tokens/admin-scoped` (#3065). The token itself is not returned. */
export type AdminScopedAccessToken = {
	id: string;
	userId: string;
	/** null when the user cannot be found. */
	user: Misskey.entities.UserLite | null;
	appId: string | null;
	/** The token name, or the app's name when the token has none. */
	name: string | null;
	/** Every permission the token has. */
	permission: string[];
	/** The read:admin:* and write:admin:* part of permission, sorted. */
	adminPermission: string[];
	createdAt: string | null;
	lastUsedAt: string | null;
};

/** What `admin/federation/inbound-ips` returns. */
export type FederationInboundIPs = {
	/** Days a record is kept after it was last seen. Older deliveries are not listed. */
	retentionDays: number;
	/** Whether IP logging (enableIpLogging) is on. When off, nothing new is recorded and only the rows left are listed. */
	loggingEnabled: boolean;
	/** Most recently seen first. */
	items: FederationInboundIP[];
};

/** The direction of a recorded federation failure (#4419). `key_fetch` is a fetch of a remote actor's public key. */
export type FederationErrorDirection = 'inbound' | 'outbound' | 'key_fetch';

/** Why a federation failure was recorded (#4419). */
export type FederationErrorReason =
	| 'signature_malformed'
	| 'http_message_signature'
	| 'header_unsigned'
	| 'host_header_mismatch'
	| 'digest_missing'
	| 'digest_invalid'
	| 'digest_mismatch'
	| 'date_skew'
	| 'signed_headers_too_large'
	| 'no_actor'
	| 'key_fetch_failed'
	| 'keyid_host_mismatch'
	| 'key_not_found'
	| 'key_unreadable'
	| 'signature_invalid'
	| 'actor_mismatch'
	| 'activity_id_host_mismatch'
	| 'invalid_activity'
	| 'ld_signature_failed'
	| 'processing_failed'
	| 'unrelated_note'
	| 'unauthorized'
	| 'forbidden'
	| 'client_error'
	| 'ed25519_rejected'
	| 'server_error'
	| 'timeout'
	| 'connection_failed';

/** Failures of federation with the same remote server, actor, local user and reason within one minute (#4419). */
export type FederationError = {
	id: string;
	/** When the first failure of the minute happened. */
	createdAt: string;
	lastSeenAt: string;
	/** How many failures the minute had. */
	count: number;
	direction: FederationErrorDirection;
	/** The remote server. For an inbound failure before the signature was verified, the host the keyId claims. */
	host: string;
	/** The remote actor, when known. For an inbound failure whose signature was not verified, the actor the keyId resolved to, or else the keyId without its fragment (a claim, see verified). Null for outbound deliveries. */
	actorUri: string | null;
	/** The local user involved: the signer of an outbound delivery, or the owner of the personal inbox of an inbound one (only when that user exists). */
	localUserId: string | null;
	/** The type of the activity of the last failure, when known. */
	activityType: string | null;
	activityId: string | null;
	reason: FederationErrorReason;
	/** The remote server's response status, when there was a response. */
	httpStatus: number | null;
	/** A short error message, without IP addresses or control characters. */
	message: string;
	/** Whether host and actorUri were verified (a verified signature, or a delivery or key fetch this server made). When false they are what an unverified request claimed, which anyone can forge; the row does not mean that server failed. activityType and activityId of inbound rows are read from the body the sender sent and are not verified. */
	verified: boolean;
};

/** What `admin/federation/errors` returns. */
export type FederationErrors = {
	/** Days a record is kept. Older failures are not listed. */
	retentionDays: number;
	/** Newest first (oldest first when only sinceId is given). Rows are written up to a minute late, per process, so tailing with sinceId can miss rows written later with older ids. */
	items: FederationError[];
};

/** What `admin/federation/errors/summary` returns (#4421). */
export type FederationErrorsSummary = {
	/** Days counted: the failures first seen within them. */
	retentionDays: number;
	/** How many records (one per remote, reason and minute) match. */
	rows: number;
	/** The sum of their counts. */
	failures: number;
};

/** The kind of an outbound route (#4358). `none` counts requests refused before a route was chosen. */
export type OutboundRouteKind = 'proxy' | 'workers' | 'direct' | 'none' | 'unknown';

/** The state of one outbound route as one process sees it (#4358). */
export type OutboundRoute = {
	kind: OutboundRouteKind;
	/** The forward proxy's host:port (without credentials). Empty for the other kinds. */
	name: string;
	/** The route failed and is avoided until `retryAt`. */
	down: boolean;
	downSince: string | null;
	retryAt: string | null;
	/** The relay Worker reached its daily limit and is not used until 00:00 UTC. */
	quotaReached: boolean;
	/** An administrator turned the relay Worker off. */
	disabled: boolean;
};

/** The routes of one running process, in the order of `proxies` (the purposes of `relay.preferFor` try the relay Worker first). */
export type OutboundProcess = {
	/** host/pid of the process. */
	id: string;
	/** The process role (`both`, `server` or `queue`). */
	role: string;
	updatedAt: string;
	/** Empty when no forward proxy is configured: every request goes direct. */
	routes: OutboundRoute[];
};

/** One cell of the outbound request counts. */
export type OutboundCount = {
	kind: OutboundRouteKind;
	/** The forward proxy's host:port for `proxy`, empty for the other kinds. */
	route: string;
	purpose: 'deliver' | 'fetch' | 'media' | 'other';
	/** `retried`: the route did not deliver the request, which was sent again through the next route. */
	result: 'response' | 'error' | 'retried';
	count: number;
};

/** The outbound request counts of one UTC day. */
export type OutboundDay = {
	/** YYYY-MM-DD (UTC). */
	date: string;
	counts: OutboundCount[];
};

/** What `admin/outbound/status` returns (#4358). */
export type OutboundStatus = {
	relay: {
		/** `proxies` names the relay Worker. */
		configured: boolean;
		/** Turned off from the admin page (`admin/outbound/relay/update`). */
		disabled: boolean;
		dailyLimit: number;
		/** Requests sent to the relay Worker today (UTC), every process together. */
		todayCount: number;
		/** The purposes whose requests may use the relay Worker (`workersRelay.purposes`). Empty when it is not configured. */
		purposes: ('deliver' | 'fetch')[];
		/** The purposes that try the relay Worker before every forward proxy (`workersRelay.preferFor`, #4413). */
		preferFor: ('deliver' | 'fetch')[];
	};
	/** The processes that reported their routes in the last minute. */
	processes: OutboundProcess[];
	/** Today first, then the 7 days before (UTC). */
	days: OutboundDay[];
};

/** The last run of a cron job (#3050). */
export type CronJobRun = {
	startedAt: string;
	/** `null` while the run is in progress (or when the process stopped during it). */
	finishedAt: string | null;
	/** 0 while the run is in progress. */
	durationMs: number;
	/** `aborted` is a run whose context was canceled (the process stopped, the workers were scaled down, or the job lost its lock); not counted as a failure. */
	result: 'running' | 'success' | 'failure' | 'aborted';
	/** The error of a failed run, shortened. */
	error: string | null;
	/** What the job reported it did (rows deleted, items sent). `null` when the job does not report a count. */
	processed: number | null;
	/** When the last successful run finished. */
	lastSuccessAt: string | null;
	/** When the last run that reported a positive count finished. */
	lastActiveAt: string | null;
};

/** A registered cron job (#3050). */
export type CronJob = {
	taskType: string;
	/** The plugin that registered the job, or `null` for a built-in job. */
	plugin: string | null;
	/** The cron expression, read in `timeZone`. */
	cron: string;
	/** When this expression was first registered. */
	registeredAt: string;
	/** `null` when the expression cannot be read. */
	nextRunAt: string | null;
	/** The job has not started for two scheduled runs since it last started (or since it was registered). */
	stale: boolean;
	/** The last finished run failed. */
	failed: boolean;
	/** `null` when the job has not run since it was registered. */
	last: CronJobRun | null;
};

/** What `admin/queue/cron-jobs` returns (#3050). */
export type CronJobsReport = {
	/** The time zone the cron expressions are read in. */
	timeZone: string;
	jobs: CronJob[];
};

/** What a relay delivered on one UTC day, by activity kind (#3059). */
export type RelayReceiptDay = {
	/** YYYY-MM-DD (UTC). */
	date: string;
	counts: { kind: string; count: number }[];
};

/** A registered relay with what it delivered and what failed to reach it (#3059). */
export type RelayHealth = {
	id: string;
	inbox: string;
	status: 'requesting' | 'accepted' | 'rejected';
	/** `null` when nothing was received since the counting started. */
	lastReceivedAt: string | null;
	/** When the subscription was last accepted, if recorded. */
	acceptedAt: string | null;
	/** Today first, then the 7 days before (UTC). */
	received: RelayReceiptDay[];
	/** Deliveries from this server to the relay that failed in the same days, by kind and class, the most first. */
	deliveryFailures: { kind: string; class: DeliveryOutcomeClass; count: number }[];
	/** An accepted relay that delivered nothing for `staleAfterDays`. */
	stale: boolean;
};

/** What `admin/relays/health` returns (#3059). */
export type RelaysHealthReport = {
	/** When the counting started, or `null` before any process counted. */
	trackingSince: string | null;
	staleAfterDays: number;
	/** Receipts of the read days dropped over the per-flush cap. */
	dropped: number;
	relays: RelayHealth[];
};

/** A goneSuspended instance and the follow relations left with it. */
export type GoneInstance = {
	host: string;
	/** When it was judged gone. `null` when that was not recorded (for example, suspended by Misskey). */
	suspendedAt: string | null;
	followers: number;
	following: number;
	followRequests: number;
};

/** What `admin/federation/clean-gone-instance` removed. */
export type GoneInstanceCleanResult = {
	host: string;
	/** Follows from the gone instance to local users. */
	removedFollowers: number;
	/** Follows from local users to the gone instance. */
	removedFollowing: number;
	removedFollowRequests: number;
	/** Follow relations left over the per-run limit. */
	remaining: number;
};

/** How an outgoing delivery ended. */
export type DeliveryOutcomeClass = 'success' | 'gone' | 'rateLimited' | 'clientError' | 'serverError' | 'transport';

/** How an incoming activity was handled. */
export type InboxOutcomeClass =
	| 'accepted'
	| 'unsupported'
	| 'signatureFailed'
	| 'blocked'
	| 'actorUnauthorized'
	| 'ldSignatureFailed'
	| 'processingError'
	| 'duplicate';

/** The outcomes of one host in the window of `admin/federation/delivery-health` or `inbox-health`. */
export type FederationHostHealth<C extends DeliveryOutcomeClass | InboxOutcomeClass = DeliveryOutcomeClass | InboxOutcomeClass> = {
	host: string;
	success: number;
	failure: number;
	/** Only the classes that occurred. */
	byClass: Partial<Record<C, number>>;
	/** The upper bound of the histogram bucket, or -1 past the largest bucket. */
	latencyP50Ms: number;
	/** The upper bound of the histogram bucket, or -1 past the largest bucket. */
	latencyP95Ms: number;
	/** The last failure recorded for the host, if any. */
	lastError?: {
		at: string;
		class: C;
		status: number;
		message: string;
	};
};

/** Deliveries of one activity kind and class on one day, every host together (#3060). */
export type DeliveryKindTotal = {
	/** The activity type, and the object's type after a slash for Create / Update / Delete / Undo / Accept / Reject (`Update/Note`, `Accept/QuoteRequest`). `unknown` for jobs queued before the kind was recorded, `other` when the type could not be read. */
	kind: string;
	class: DeliveryOutcomeClass;
	count: number;
};

/** Failed deliveries to one host of one activity kind and class on one day (#3060). */
export type DeliveryKindFailure = DeliveryKindTotal & {
	host: string;
};

/** The deliveries of one UTC day by activity kind (#3060). */
export type DeliveryActivitiesDay = {
	/** YYYY-MM-DD (UTC). */
	date: string;
	/** Every delivery by kind and class, successes included. */
	totals: DeliveryKindTotal[];
	/** The failed deliveries by host, kind and class, the most first. */
	failures: DeliveryKindFailure[];
	/** Failures left out of `failures` over the caps. `totals` still counts them. */
	dropped: number;
	/** Failure rows past the per-day limit (500, the most first) that were not returned. */
	omittedFailures: number;
};

/** What `admin/federation/delivery-activities` returns (#3060). */
export type DeliveryActivitiesReport = {
	/** Today first, then the 7 days before (UTC). */
	days: DeliveryActivitiesDay[];
};

/** A host whose deliveries are stopped by the breaker or spaced out after 429. */
export type DeliveryBreakerState = {
	host: string;
	/**
	 * Whether the breaker is open (deliveries are stopped). When `false`, the
	 * host is only throttled after 429, or the delayed deliveries are being sent.
	 */
	open: boolean;
	consecutiveFailures: number;
	openedAt: string | null;
	nextProbeAt: string | null;
	probeIntervalSeconds: number;
	/** Until when deliveries are held after 429. `null` when not throttled. */
	throttledUntil: string | null;
	/** The last time a delayed delivery is scheduled for. `null` when none is left. */
	reservedUntil: string | null;
};

/** The result of `admin/federation/delivery-health` and `inbox-health`. */
export type FederationHealthReport<C extends DeliveryOutcomeClass | InboxOutcomeClass> = {
	/**
	 * The requested window after the default and the cap, in seconds. The counts
	 * are aggregated in whole minutes (at least one), so a shorter or uneven
	 * window covers the minutes it rounds down to.
	 */
	windowSeconds: number;
	/** The most failures first. */
	hosts: FederationHostHealth<C>[];
	/** The total number of hosts dropped by the in-memory cap. */
	evictedHosts: number;
	/** Always empty for `inbox-health`. */
	breakers: DeliveryBreakerState[];
};

/** One local account that used the IP searched with `admin/ip/accounts`. */
export type IPSearchAccount = {
	user: Misskey.entities.UserLite;
	isSuspended: boolean;
	isDeleted: boolean;
	/** The account's last activity (not of this IP). `null` when unknown. */
	lastActiveDate: string | null;
	/** The first observation of this IP by the account. */
	firstSeenAt: string;
	/** The last observation of this IP by the account. */
	lastSeenAt: string;
	/** The number of stored observations, not of connections. */
	observationCount: number;
};

/**
 * The result of `admin/ip/accounts`.
 *
 * 一致が無いことを「記録が無い」と取り違えないための材料 (loggingEnabled /
 * hasAnyHistory / droppedCount) も一緒に返る。
 */
export type IPAccountsResult = {
	/** The normalized form actually searched. */
	ip: string;
	loggingEnabled: boolean;
	hasAnyHistory: boolean;
	sinceDays: number;
	/** How long IP records are kept, in days. */
	retentionDays: number;
	limit: number;
	offset: number;
	/**
	 * Decided before the accounts are resolved. `accounts` can be empty while
	 * this is `true`; then read on with `offset + limit`.
	 */
	hasMore: boolean;
	/** Rows on this page dropped because the account could not be resolved or is not visible to the caller. */
	droppedCount: number;
	accounts: IPSearchAccount[];
};

/** What an IP lookup recorded in `admin/ip/lookup-log` started from. */
export type IPLookupKind = 'ip' | 'relatedAccounts' | 'signins' | 'userIps' | 'driveFile';

/** One recorded IP lookup. */
export type IPLookupLogEntry = {
	id: string;
	/** The moderator who looked up. `null` when the account cannot be resolved. */
	user: Misskey.entities.UserLite | null;
	userId: string;
	kind: IPLookupKind;
	/** The IP looked up. An empty string unless the lookup started from an IP. */
	ip: string;
	/** The user looked up. `null` when there is none or it cannot be resolved. */
	targetUser: Misskey.entities.UserLite | null;
	/** An empty string when the lookup did not start from a user. */
	targetUserId: string;
	sinceDays: number;
	/** The number of results returned (the results themselves are not recorded). */
	resultCount: number;
	createdAt: string;
};

/** The result of `admin/ip/lookup-log`. */
export type IPLookupLogResult = {
	/** How long lookups are recorded, in days. */
	retentionDays: number;
	limit: number;
	offset: number;
	hasMore: boolean;
	/** Newest first. */
	entries: IPLookupLogEntry[];
};

/** One IP shared by the target and a candidate of `admin/ip/related-accounts`. */
export type IPRelatedSharedIP = {
	ip: string;
	targetLastSeenAt: string;
	candidateLastSeenAt: string;
	/** Accounts that used the IP in the window, including the target. */
	ipAccountCount: number;
	/** When `true`, `ipAccountCount` is a lower bound (the count reached the cap). */
	ipAccountCountIsLowerBound: boolean;
	/** The elapsed days used for the time decay. */
	elapsedDays: number;
};

/** An account that shared at least one IP with the target. */
export type IPRelatedCandidate = {
	user: Misskey.entities.UserLite;
	isSuspended: boolean;
	isDeleted: boolean;
	/** The account's last activity. `null` when unknown. */
	lastActiveDate: string | null;
	sharedIpCount: number;
	/** Only for ordering. Not a probability, and can exceed 1. */
	score: number;
	/** The heaviest first. */
	sharedIps: IPRelatedSharedIP[];
};

/** The result of `admin/ip/related-accounts`. */
export type IPRelatedAccountsResult = {
	/** The target user. */
	user: Misskey.entities.UserLite;
	loggingEnabled: boolean;
	hasAnyHistory: boolean;
	sinceDays: number;
	retentionDays: number;
	/** The half-life of the time decay, in days. */
	halfLifeDays: number;
	/** The number of the target's IPs used (after the cap). */
	targetIpCount: number;
	/** `targetIpsTruncated || candidatesTruncated`. */
	truncated: boolean;
	targetIpsTruncated: boolean;
	candidatesTruncated: boolean;
	limit: number;
	offset: number;
	hasMore: boolean;
	/** Candidates on this page dropped because the account could not be resolved or is not visible to the caller. */
	droppedCount: number;
	candidates: IPRelatedCandidate[];
};

/** An index that has not been scanned since the statistics were reset. */
export type DatabaseIndexStat = {
	table: string;
	index: string;
	scans: number;
	/** An estimate from `pg_class.relpages`. */
	sizeBytes: number;
	/** A unique or primary key index (it backs a constraint). */
	unique: boolean;
	primary: boolean;
};

export type DatabaseTableStat = {
	table: string;
	liveRows: number;
	deadRows: number;
	deadRatio: number;
	/**
	 * An estimate from `pg_class.relpages`, including TOAST and indexes. `null`
	 * when the table has not been measured yet (never vacuumed or analyzed, or
	 * truncated and not measured since).
	 */
	sizeBytes: number | null;
	/** The newer of the manual and the automatic run. `null` when never. */
	lastVacuum: string | null;
	/** The newer of the manual and the automatic run. `null` when never. */
	lastAnalyze: string | null;
	modifiedSinceAnalyze: number;
	/** Known only when the database role can see other roles' VACUUM. */
	vacuuming: boolean;
};

/** A table that looks bloated or not vacuumed enough. */
export type DatabaseHealthProblem = {
	table: string;
	kind: 'bloat' | 'vacuum';
	detail: string;
};

/** The result of `admin/database-health`. */
export type DatabaseHealthReport = {
	generatedAt: string;
	/** The last recorded statistics reset. `null` when none is recorded. */
	statsReset: string | null;
	replicasConfigured: boolean;
	autovacuumThreshold: number;
	autovacuumScaleFactor: number;
	/** Zero or less when the server has no such setting or it is disabled. */
	autovacuumMaxThreshold: number;
	unusedIndexes: DatabaseIndexStat[];
	tables: DatabaseTableStat[];
	problems: DatabaseHealthProblem[];
};

/** The result of `admin/server-metrics`: the running server process. */
export type ServerMetrics = {
	/** Zero when the start time is unknown. */
	uptimeMs: number;
	version: {
		misskey: string;
		mkGo: string;
	};
	go: {
		goroutines: number;
		gomaxprocs: number;
		heapAllocBytes: number;
		heapSysBytes: number;
		heapObjects: number;
		gcNum: number;
		/** Zero before the first GC. */
		lastGcPauseNs: number;
		gcCpuFraction: number;
	};
};

/** A server plugin compiled into the server. */
export type ServerPluginInfo = {
	name: string;
	version: string;
	apiVersion: number;
	/** The runtime setting (`plugins.<name>.enabled`). */
	enabled: boolean;
	/** What the plugin declares, not what this process wired. */
	routes: boolean;
	jobs: boolean;
	effectivePolicies: boolean;
	migrations: number;
	schema: string;
	/** The setting keys only. The values are never returned. */
	configKeys: string[];
	/**
	 * The secret names the plugin declares. Neither the values nor whether they
	 * are set; administrators read that from `plugin/<name>/_secrets`.
	 */
	secrets: string[];
	/**
	 * What the plugin asks the browser to allow beyond the defaults, in the
	 * terms of the header it changes (e.g. `connect-src https:`). It takes
	 * effect only while the plugin is enabled.
	 */
	browser: string[];
};

/** One secret of a server plugin, as `plugin/<name>/_secrets` returns it. The value is never returned. */
export type PluginSecretInfo = {
	name: string;
	description: string;
	/** Whether the plugin declares it. Only declared secrets can be entered from the control panel. */
	declared: boolean;
	configured: boolean;
	/** False when the stored value does not decrypt with the current `pluginSecretKey`. */
	readable: boolean;
	/** The last 4 characters of a value at least 20 characters long. */
	hint: string | null;
	updatedAt: string | null;
};

/** The result of `plugin/<name>/_secrets` (administrators only). */
export type PluginSecretList = {
	/** False when `pluginSecretKey` is not configured; nothing can be stored or deleted then. */
	available: boolean;
	secrets: PluginSecretInfo[];
};

/** One cell of `admin/drive/usage`. */
export type DriveUsageBucket = {
	/** The number of drive file rows. */
	count: number;
	/** The sum of the rows' `size`, in bytes, as the database knows it. */
	size: number;
	/** How many of `count` are links (rows that hold no bytes of their own). */
	linkCount: number;
};

/** What a drive file is used as, in `admin/drive/usage`. */
export type DriveUsageKind = 'attachment' | 'avatar' | 'banner' | 'emoji' | 'other';

export type DriveUsageOrigin = 'local' | 'remote';

/** The result of `admin/drive/object-storage-migration/status` (#4180 - #4183, #4197). */
export type DriveObjectStorageMigrationStatus = {
	/** Whether object storage is configured, so files have somewhere to go. */
	objectStorageEnabled: boolean;
	/** The operation running now, or null when none is. */
	running: 'migrate' | 'verify' | 'purge' | 'restore' | 'cleanup' | null;
	/** Files still stored locally. */
	localFiles: number;
	/** Files the migration copied to object storage (the files `restore` moves back). */
	migratedFiles: number;
	/** Files whose last migration attempt failed. */
	failedFiles: number;
	/** The most recent failures, newest first (at most 100). */
	failures: DriveObjectStorageMigrationFailure[];
	/** Migrated files whose copy was verified to match the recorded size and md5. */
	verifiedFiles: number;
	/** Files whose last verification failed. */
	verifyFailedFiles: number;
	/** The most recent verification failures, newest first (at most 100). */
	verifyFailures: DriveObjectStorageMigrationFailure[];
	/** Verified files whose local copy has not been deleted. */
	purgeableFiles: number;
	/** Migrated files whose local copy was deleted. */
	localDeletedFiles: number;
	/** Files whose last purge attempt failed. A mismatch keeps the local copy; a failed deletion may leave part of it. */
	purgeFailedFiles: number;
	/** The most recent purge failures, newest first (at most 100). */
	purgeFailures: DriveObjectStorageMigrationFailure[];
	/** Files whose last attempt to move back failed (they stay migrated). */
	restoreFailedFiles: number;
	/** The most recent failures to move back, newest first (at most 100). */
	restoreFailures: DriveObjectStorageMigrationFailure[];
	/** Copies the files moved back left in object storage (the copies `cleanup-copies` deletes). */
	restoredCopies: number;
	/** Copies whose last deletion failed. */
	cleanupFailedCopies: number;
	/** The most recent copies that could not be deleted, newest first (at most 100). */
	cleanupFailures: DriveObjectStorageMigrationCopyFailure[];
};

/** A copy left by moving a file back that could not be deleted (#4197). The file may have been deleted. */
export type DriveObjectStorageMigrationCopyFailure = {
	key: string;
	fileId: string;
	error: string;
	failedAt: string;
};

/** A file the migration could not copy, verify, purge or move back. */
export type DriveObjectStorageMigrationFailure = {
	fileId: string;
	error: string;
	failedAt: string;
};

/** The result of `admin/drive/usage`. */
export type DriveUsage = {
	/** When the numbers were aggregated (not when they were returned). */
	calculatedAt: string;
	elapsedMs: number;
	/** Whether a recent snapshot was reused. */
	cached: boolean;
	cacheTtlSeconds: number;
	/** The cap of `byHost` and `byUser`. */
	topLimit: number;
	/** Where the numbers come from. Not the actual usage of the object storage. */
	source: 'database';
	total: DriveUsageBucket;
	local: DriveUsageBucket;
	remote: DriveUsageBucket;
	/** Every kind and origin, zero-filled, in a fixed order. */
	byKind: (DriveUsageBucket & { kind: DriveUsageKind; origin: DriveUsageOrigin })[];
	/** Remote hosts, the largest first. */
	byHost: (DriveUsageBucket & { host: string })[];
	/** Local users, the largest first. `username` is empty when the user cannot be joined. */
	byUser: (DriveUsageBucket & { userId: string; username: string })[];
};

/** The stored remote emoji that `admin/emoji/fetch-remote-meta` looked up. */
type RemoteEmojiMetaSource = {
	emojiId: string;
	name: string;
	host: string;
	originalUrl: string;
};

/**
 * The result of `admin/emoji/fetch-remote-meta`.
 *
 * 取れなかった項目はキーごと出ない (空文字を返すと、既存の値を消す指示に読まれる)。
 * license は相手から取れなかったとき、保存済みの値があればそれが入る。
 */
export type RemoteEmojiMeta =
	| (RemoteEmojiMetaSource & {
		fetched: true;
		category?: string;
		aliases?: string[];
		license?: string;
		isSensitive?: boolean;
	})
	| (RemoteEmojiMetaSource & {
		fetched: false;
		reason: 'unsupported' | 'notFound' | 'error';
		license?: string;
	});

/**
 * The re-authentication every `admin/backup/*` request carries (#3462).
 *
 * password に加えて、TOTP のコード (またはバックアップコード) を token に入れるか、
 * `admin/backup/reauth-challenge` の challenge に対するパスキーの assertion
 * (`PublicKeyCredential.toJSON()`) を credential に入れる。credential があれば token は見ない。
 */
export type BackupReauth = {
	password: string;
	token?: string;
	credential?: Record<string, unknown>;
};

/** One migration bookkeeping table in a backup. */
export type BackupMigrationState = {
	table: string;
	version: number;
	dirty: boolean;
	missing?: boolean;
};

/** The verify stages of `elythia backup verify`, in order. */
export type BackupVerifyStage = 'readable' | 'restorable' | 'usable';

/** The last verification of a generation. */
export type BackupVerifySummary = {
	/** True when verify.json passed and belongs to the generation's current dump (the same check restore uses). */
	ok: boolean;
	verifiedAt: string | null;
	stages: { stage: BackupVerifyStage; ok: boolean; skipped?: boolean; error?: string }[];
	mismatches: { table: string; expected: number; actual: number }[];
	/** Set when verify.json could not be read, or when it passed but does not count: meta.json is missing or unreadable, or it belongs to another generation or an earlier dump. */
	error?: string;
};

/** One backup generation. */
export type BackupGeneration = {
	/** The UTC time it was taken, as `YYYYMMDDTHHMMSSZ`. */
	id: string;
	createdAt: string;
	/** `false` for an interrupted upload (no readable meta.json, or its dump is missing). It still uses storage. */
	complete: boolean;
	metaError?: string;
	/** The total bytes of every object of the generation. */
	size: number;
	objectCount: number;
	dumpSize?: number;
	encrypted: boolean;
	elythiaVersion?: string;
	elythiaCommit?: string;
	postgresVersion?: string;
	database?: string;
	migrations: BackupMigrationState[];
	/** `null` until the generation is verified. */
	verify: BackupVerifySummary | null;
};

/** The result of `admin/backup/list`. */
export type BackupOverview = {
	/** `s3` or `dir`. */
	storageType: string;
	/** Newest first. */
	generations: BackupGeneration[];
	usage: {
		/** Every object under the storage root, including ones outside the generations. */
		totalBytes: number;
		objectCount: number;
		generationCount: number;
		/** `null` unless `backup.server.pricePerGbMonth` is set. 1 GB is 2^30 bytes. */
		pricePerGbMonth: number | null;
		monthlyCost: number | null;
	};
	/** The state of the backup service. Lost when the service restarts. */
	service: {
		/** `false` when `backup.server.serviceUrl` is empty: taking and verifying are unavailable. */
		configured: boolean;
		reachable: boolean;
		error?: string;
		running: BackupJob | null;
		nextRunAt: string | null;
		lastTake: BackupJobResult | null;
		lastVerify: BackupJobResult | null;
		latestUsable: { id: string; at: string } | null;
		/** No usable generation was made within `backup.schedule.delayAfter`. */
		overdue: boolean;
		lastNotifyError?: string;
	};
};

/** A take or verify of the backup service, or a restore from the admin page holding its job slot. */
export type BackupJob = {
	kind: 'take' | 'verify' | 'restore';
	trigger: 'schedule' | 'api';
	generationId?: string;
	startedAt: string;
};

/** A finished BackupJob. */
export type BackupJobResult = BackupJob & {
	finishedAt: string;
	ok: boolean;
	/** Where it failed. */
	stage?: 'take' | 'verify' | 'prune';
	error?: string;
	/** The generations pruned after this job. */
	deleted?: string[];
};

/** The result of `admin/backup/download`. */
export type BackupDownload = {
	/** Valid until `expiresAt`. */
	url: string;
	expiresAt: string;
	/** `storage` for a presigned S3 URL, `server` for a URL served by this server. */
	via: 'storage' | 'server';
	fileName: string;
	size: number;
	/** An encrypted generation is handed out encrypted. */
	encrypted: boolean;
};

/** The steps of a restore from the admin page (#3463). */
export type BackupRestoreStep =
	| 'preparing' | 'ready' | 'entering' | 'switched' | 'resuming' | 'reverting' | 'aborting'
	| 'done' | 'failed' | 'expired' | 'aborted' | 'reverted' | 'unknown';

/** The record of a restore or a rollback from the admin page. */
export type BackupRestoreRecord = {
	opId: string;
	/** `rollback` swaps a kept database back in (#3463 (6d)). */
	kind: 'restore' | 'rollback';
	step: BackupRestoreStep;
	/** Empty for a rollback. */
	generationId: string;
	/** The database name of the server (`db.db`). */
	database: string;
	/** Where the generation is restored before the switch; for a rollback, the kept database it swaps back in. */
	target: string;
	/** The name the current database keeps after the switch. */
	before: string;
	/** The name the swapped-in database keeps when it is put back aside (for a rollback, `target`). */
	aside?: string;
	userId: string;
	error?: string;
	createdAt: string;
	updatedAt: string;
	readyAt?: string;
};

/** The progress of a restore from the admin page. */
export type BackupRestoreStatus = {
	record: BackupRestoreRecord;
	journal: { at: string; step: string; message: string }[];
	/** The maintenance this restore drives, while it is on. */
	maintenance: {
		phase: 'entering' | 'held' | 'resuming';
		startedAt: string;
		heldAt?: string;
		waitingFor?: string[] | null;
		blockers?: { server: string; pid: number; user: string; application: string; addr: string }[] | null;
	} | null;
	/** The restore ended (done, failed, expired, aborted, reverted or unknown). */
	final: boolean;
};

/** A database kept by a restore or a rollback, which a rollback can swap back in. */
export type BackupKeptDatabase = {
	name: string;
	/** `before_restore`: swapped out by a restore. `rolled_back`: swapped out by a rollback (or the revert of a failed restore). */
	kind: 'before_restore' | 'rolled_back';
	/** When it was swapped out (the time in its name). */
	at: string;
	/** Bytes, or null when the database user cannot read it. */
	size: number | null;
	/** Null when the migration tables could not be read. */
	migrations: BackupMigrationState[] | null;
	/** Behind the bundled migrations: a rollback migrates it before the switch. */
	needsMigration: boolean;
	/** Why a rollback refuses it. Absent when it can be rolled back to. */
	problem?: 'migrationTooNew' | 'migrationDirty' | 'notElythia' | 'unreadable';
};

/** The result of `admin/backup/restore/candidates`. */
export type BackupKeptDatabases = {
	/** The database name of the server (`db.db`). */
	database: string;
	/** Newest first. */
	databases: BackupKeptDatabase[];
};

/**
 * Identifies one restore and the session that prepared it. Kept by the admin
 * page only; it is not a credential on its own (the session token must match).
 */
export type BackupRestoreTicket = {
	opId: string;
	ticket: string;
};
