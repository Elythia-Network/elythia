package federation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/activitypub/mfm"
	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/misc/remoteurl"
	"github.com/elythia-network/elythia/internal/model"
)

// handleChatCreate processes a Note flagged with `_misskey_talk: true`
// inside a Create activity (CherryPick / レガシー Misskey の 1-on-1 chat
// federation, #692)。
//
// `to` は CherryPick の renderChatMessage が string[] で出すが、互換性のため
// 単一文字列 / 配列の両方を受け付ける。配列の場合は先頭エントリを recipient
// として扱う。**1-on-1 経路なのでそれで正しい。**
//
// group chat は別プロトコルで、note の `@context` に room URI が入る形で届く。
// Create の入口 (`chatRoomURIFromContext`) が先に振り分け、
// `handleChatRoomMessageCreate` → `CreateRoomMessageViaAP` が room のメンバー
// 全員に配る。ここに複数 recipient が来ることはない。
func (p *Processor) handleChatCreate(sender *model.User, noteURI, content, mfmSource string, toRaw json.RawMessage, sourceHost string, attachment corechat.RemoteAttachment) error {
	if p.chatService == nil {
		return ErrUnsupportedActivity
	}
	if noteURI == "" {
		return fmt.Errorf("chat create: missing note id")
	}
	if sender.IsLocal() {
		return fmt.Errorf("chat create: sender %s is local (loopback?)", sender.ID)
	}
	to, err := readRecipientURI(toRaw)
	if err != nil {
		return fmt.Errorf("chat create: %w", err)
	}
	// chat は cherrypick 由来で本家に対応が無いので、ExtractLocalUserID
	// (本家 fetchPerson の最後の段) ではなく従来どおり `users` の次の段で読む
	// (#3330)。ローカルの利用者の行に uri は無いので、自分のサーバーの URI は uri では
	// 引かない (#4585)。
	var recipient *model.User
	if localID := p.resolver.localUserIDFromAPID(to); localID != "" {
		recipient, err = p.userRepo.FindByID(localID)
	} else {
		recipient, err = p.userRepo.FindByURI(to)
	}
	if err != nil {
		return fmt.Errorf("chat create: resolve recipient: %w", err)
	}
	if !recipient.IsLocal() {
		return fmt.Errorf("chat create: recipient %s is not local", to)
	}
	if err := p.resolver.RequireInboundLocalUser(recipient, sourceHost); err != nil {
		return err
	}
	_, err = p.chatService.CreateMessageViaAP(context.Background(), noteURI, sender, recipient.ID, content, mfmSource, attachment)
	// 列に収まらない uri は retry しても解決しないので drop する (#2726)。
	// 受信者がロールでチャットを使えないときも、送り直されても結果は変わらない。
	if errors.Is(err, corechat.ErrInvalidTarget) || errors.Is(err, corechat.ErrRecipientChatUnavailable) {
		slog.Warn("chat create: message cannot be stored", "actor", sender.ID, "err", err)
		return ErrUnsupportedActivity
	}
	return err
}

// readRecipientURI extracts the first recipient URI from a `to` field that
// may be either a JSON string or a JSON array of strings. Empty / missing
// values produce an error so the caller can distinguish "malformed" from
// "valid but addressed to public".
func readRecipientURI(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("missing 'to' field")
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if single == "" {
			return "", errors.New("'to' is empty")
		}
		return single, nil
	}
	var multi []string
	if err := json.Unmarshal(raw, &multi); err == nil {
		for _, s := range multi {
			if s != "" {
				return s, nil
			}
		}
		return "", errors.New("'to' has no usable recipient")
	}
	return "", errors.New("'to' is neither string nor array")
}

// chatMFMWithHashtags converts the HTML content of a chat message that carries
// Hashtag tags. It returns "" when there are none; the chat service then
// converts the content itself.
//
// HTMLのリンクをハッシュタグに戻すには、一緒に届いたtagの一覧が要る。chatの
// サービスへ渡すのは本文だけなので、一覧の見えるここで変換する。
func chatMFMWithHashtags(content string, rawTag json.RawMessage) string {
	var tags activitypub.APObjectList
	if len(rawTag) == 0 || json.Unmarshal(rawTag, &tags) != nil {
		return ""
	}
	names := extractHashtagTagNames(tags)
	if len(names) == 0 {
		return ""
	}
	return mfm.FromHTML(content, names...)
}

// chatExtras returns the loader that stores what came with a chat message by
// sender: the first usable attachment and the custom emoji of its tag. It is
// nil when the message has neither.
//
// 絵文字を保存できなくても、メッセージは受け取る。名前が文字のまま見えるだけで、本文は
// 失われない。添付を保存できずに受け取り直すときは、絵文字も次に回す。
func (r *Resolver) chatExtras(sender *model.User, attachment, tag json.RawMessage, noteSensitive bool) corechat.RemoteAttachment {
	storeFile := r.chatAttachment(sender, attachment, noteSensitive)
	var tags activitypub.APObjectList
	if len(tag) == 0 || json.Unmarshal(tag, &tags) != nil {
		return storeFile
	}
	emojis := extractEmojiTags(tags)
	if len(emojis) == 0 || sender.Host == nil {
		return storeFile
	}
	return func() (string, error) {
		fileID := ""
		if storeFile != nil {
			var err error
			if fileID, err = storeFile(); err != nil {
				return "", err
			}
		}
		r.upsertEmojis(emojis, *sender.Host)
		return fileID, nil
	}
}

// chatAttachment returns the loader that stores the first usable attachment of
// a chat message by sender, or nil when the message has none. noteSensitive is
// the `sensitive` of the message itself.
//
// chat_message は添付を 1 件しか持てないので、先頭の 1 件だけを使う。添付の形の検査・
// 行の再利用・メディアサイレンスはノートと同じ。連合のルールは投稿に対する設定で、
// チャットは本文にも当てていないので、添付にも当てない。
func (r *Resolver) chatAttachment(sender *model.User, raw json.RawMessage, noteSensitive bool) corechat.RemoteAttachment {
	var list activitypub.APObjectList
	if len(raw) == 0 || json.Unmarshal(raw, &list) != nil {
		return nil
	}
	docs := extractAttachments(list, noteSensitive)
	if len(docs) == 0 {
		return nil
	}
	return func() (string, error) {
		ids := r.upsertAttachments(docs[:1], &sender.ID, sender.Host, false)
		if len(ids) == 0 {
			if media, ok := remoteurl.Media(docs[0].URL); r.driveFileRepo == nil || !ok || !fitsColumn(media, driveFileURLMaxRunes) {
				return "", nil
			}
			// 保存できる添付なのに行が無いのは、DB の障害。添付を落としたまま受け取ると、
			// 送り直しは重複として捨てられ、添付が戻らない。
			return "", fmt.Errorf("cannot store the attachment")
		}
		// ノートは印を付けられない添付があると投稿ごと畳むが、
		// チャットには畳む先 (CW) が無い。ここで使うのは送り手自身の行だけで、付けられない
		// のは DB の障害かレプリカの遅れなので、そのまま見せずに受け取り直す。
		if !r.markMediaSilencedFiles(ids, sender.ID, sender.Host) {
			return "", fmt.Errorf("cannot mark the file %s of a media-silenced host sensitive", ids[0])
		}
		return ids[0], nil
	}
}

// handleChatMessage processes an inbound Misskey:ChatMessage activity
// (CherryPick v12 federation). The activity itself IS the message object
// (not wrapped in Create), so act.ID is the message URI.
func (p *Processor) handleChatMessage(act genericActivity) error {
	if p.chatService == nil {
		return ErrUnsupportedActivity
	}
	// attributedTo と actor の一致を検証
	var raw struct {
		AttributedTo string `json:"attributedTo"`
		To           string `json:"to"`
		Content      string `json:"content"`
		// Create 経由の probe と同じ 3 段で MFM の原文も拾う。
		Source *struct {
			Content   string `json:"content"`
			MediaType string `json:"mediaType"`
		} `json:"source"`
		MisskeyContent string                   `json:"_misskey_content"`
		Tag            json.RawMessage          `json:"tag"`
		Attachment     json.RawMessage          `json:"attachment"`
		Sensitive      activitypub.APTruthyBool `json:"sensitive"`
	}
	if err := json.Unmarshal(act.raw, &raw); err != nil {
		return fmt.Errorf("chat message: unmarshal: %w", err)
	}
	if raw.AttributedTo == "" || raw.AttributedTo != act.Actor {
		return fmt.Errorf("chat message: attributedTo (%s) != actor (%s)", raw.AttributedTo, act.Actor)
	}
	if raw.To == "" {
		return fmt.Errorf("chat message: missing 'to' field")
	}
	// actor (送信者) を解決
	sender, err := p.resolver.ResolveActor(act.Actor)
	if err != nil {
		return fmt.Errorf("chat message: resolve sender: %w", err)
	}
	// ローカルユーザーはDB上URI==nilのためFindByURIでは解決できない。
	// handleAcceptと同じパターンでlocalUserIDFromAPID→FindByIDにフォールバック
	// (chat は本家に対応が無いので、従来どおり `users` の次の段で読む、#3330)。
	recipient, err := p.userRepo.FindByURI(raw.To)
	if err != nil {
		if localID := p.resolver.localUserIDFromAPID(raw.To); localID != "" {
			recipient, err = p.userRepo.FindByID(localID)
		}
		if err != nil {
			return fmt.Errorf("chat message: resolve recipient: %w", err)
		}
	}
	if !recipient.IsLocal() {
		return fmt.Errorf("chat message: recipient %s is not local", raw.To)
	}
	if err := p.resolver.RequireInboundLocalUser(recipient, inboundActorHost(act.Actor)); err != nil {
		return err
	}
	// **id を配送元ホストに縛る。** `Create` + `_misskey_talk` 側と同じ理由で、
	// ここも `act.ID` をそのままメッセージの uri として保存する
	// (`CreateMessageViaAP` の呼び出しはこの 2 箇所だけ)。片方だけ塞いでも、
	// この兄弟の活動型で同じ squat が通る。
	if !sameDeliveryHost(act.Actor, act.ID) {
		slog.Warn("federation: chat message id host does not match delivering actor",
			"actor", act.Actor, "id", act.ID)
		return ErrUnsupportedActivity
	}
	mfmSource := ""
	if raw.Source != nil && raw.Source.MediaType == "text/x.misskeymarkdown" {
		mfmSource = raw.Source.Content
	}
	if mfmSource == "" {
		mfmSource = raw.MisskeyContent
	}
	if mfmSource == "" {
		mfmSource = chatMFMWithHashtags(raw.Content, raw.Tag)
	}
	_, err = p.chatService.CreateMessageViaAP(context.Background(), act.ID, sender, recipient.ID, raw.Content, mfmSource,
		p.resolver.chatExtras(sender, raw.Attachment, raw.Tag, raw.Sensitive.Bool()))
	// handleChatCreate と同じ理由で non-retry に落とす (#2726)。
	// 受信者がロールでチャットを使えないときも、送り直されても結果は変わらない。
	if errors.Is(err, corechat.ErrInvalidTarget) || errors.Is(err, corechat.ErrRecipientChatUnavailable) {
		slog.Warn("chat message: message cannot be stored", "actor", act.Actor, "err", err)
		return ErrUnsupportedActivity
	}
	return err
}
