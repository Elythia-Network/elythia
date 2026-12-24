package ld

// InboxCompactContext returns the JSON-LD context an LD-signed inbound
// activity is compacted into before it is verified and handed to the
// activity handlers. It mirrors upstream Misskey TS `CONTEXT`
// (`core/activitypub/misc/contexts.ts`: AS 2.0 + W3C Security v1 + the
// extension term definitions), so the compacted document has the same shape
// upstream's InboxProcessorService passes to ApInboxService.
//
// A fresh value is returned on every call because json-gold may keep
// references into the context while processing; sharing one instance across
// requests would let one compaction observe another's state.
func InboxCompactContext() []any {
	// **upstream の CONTEXT と同じ語彙にしておくことが要点。** compact 後の
	// 文書で handler が読めるキーは「署名された RDF の述語のうち、この context
	// で短縮できたもの」になる。ここに無い語は完全 IRI (例: `toot:blurhash`) で
	// 残って handler からは見えなくなる。
	//
	// **署名対象外の述語を落とす役目は、この context には無い。** AS2 の
	// `@vocab: "_:"` で blank node IRI になった述語は、ここに同じ名前の語が
	// あれば `_:<name>` のまま残るが、無ければ `@vocab` で元の短い名前に戻る。
	// そういう述語を持つ文書は、検証が失敗にする (Processor.NormalizeStrict)。
	//
	// mk-go の送信用 context (activitypub.MisskeyContext) とは 2 点違う:
	// `quoteUrl` を upstream は `as:quoteUrl`、mk-go は `misskey:quoteUrl` に
	// 割り当てており、`schema` の IRI も `http://schema.org#` と
	// `http://schema.org/` で違う。受信側は upstream と同じ形を handler に
	// 渡すのが目的なので upstream に合わせる (mk-go 由来の転送活動では
	// `quoteUrl` が `misskey:quoteUrl` のまま残るが、引用は `_misskey_quote`
	// でも届く)。
	return []any{
		"https://www.w3.org/ns/activitystreams",
		"https://w3id.org/security/v1",
		map[string]any{
			"Key": "sec:Key",
			// as non-standards
			"manuallyApprovesFollowers": "as:manuallyApprovesFollowers",
			"sensitive":                 "as:sensitive",
			"Hashtag":                   "as:Hashtag",
			"quoteUrl":                  "as:quoteUrl",
			// Mastodon
			"toot":         "http://joinmastodon.org/ns#",
			"Emoji":        "toot:Emoji",
			"featured":     "toot:featured",
			"discoverable": "toot:discoverable",
			// schema
			"schema":        "http://schema.org#",
			"PropertyValue": "schema:PropertyValue",
			"value":         "schema:value",
			// Misskey
			"misskey":                               "https://misskey-hub.net/ns#",
			"_misskey_content":                      "misskey:_misskey_content",
			"_misskey_quote":                        "misskey:_misskey_quote",
			"_misskey_reaction":                     "misskey:_misskey_reaction",
			"_misskey_votes":                        "misskey:_misskey_votes",
			"_misskey_summary":                      "misskey:_misskey_summary",
			"_misskey_followedMessage":              "misskey:_misskey_followedMessage",
			"_misskey_requireSigninToViewContents":  "misskey:_misskey_requireSigninToViewContents",
			"_misskey_makeNotesFollowersOnlyBefore": "misskey:_misskey_makeNotesFollowersOnlyBefore",
			"_misskey_makeNotesHiddenBefore":        "misskey:_misskey_makeNotesHiddenBefore",
			"_misskey_license":                      "misskey:_misskey_license",
			"freeText": map[string]any{
				"@id":   "misskey:freeText",
				"@type": "schema:text",
			},
			"isCat": "misskey:isCat",
			// Firefish / Sharkey / Elythia (#4499)。upstream の CONTEXT には無い。今は compact
			// した本文から Person を読む handler は無い (Update(Person) は actor を取り直す) が、
			// 読むようになったときに完全 IRI で残って見落とさないよう、語を揃えておく
			"firefish":   "https://joinfirefish.org/ns#",
			"speakAsCat": "firefish:speakAsCat",
			// cheripia のアバターデコレーション (#4262)。cheripia の CONTEXT と同じ語。
			// 無いと、LD 署名付きの Update(Person) で `_cheripia_decorations` が完全な
			// IRI のまま残り、handler から見えなくなる。
			"kozakura":              "https://activitypub.kzkr.xyz/ns#",
			"_cheripia_decorations": "kozakura:_cheripia_decorations",
			"Decoration":            "kozakura:Decoration",
			"required_properties":   "kozakura:required_properties",
			"angle":                 map[string]any{"@id": "kozakura:angle", "@type": "xsd:double"},
			"flipV":                 map[string]any{"@id": "kozakura:flipV", "@type": "xsd:boolean"},
			"flipH":                 map[string]any{"@id": "kozakura:flipH", "@type": "xsd:boolean"},
			"offsetX":               map[string]any{"@id": "kozakura:offsetX", "@type": "xsd:double"},
			"offsetY":               map[string]any{"@id": "kozakura:offsetY", "@type": "xsd:double"},
			"scale":                 map[string]any{"@id": "kozakura:scale", "@type": "xsd:double"},
			"opacity":               map[string]any{"@id": "kozakura:opacity", "@type": "xsd:double"},
			// vcard
			"vcard": "http://www.w3.org/2006/vcard/ns#",
		},
	}
}
