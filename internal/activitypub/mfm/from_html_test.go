package mfm

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFromHTML(t *testing.T) {
	tests := []struct {
		name string
		html string
		want string
	}{
		// --- TS本家テストケースと同等 ---
		{
			name: "p",
			html: "<p>a</p><p>b</p>",
			want: "a\n\nb",
		},
		{
			name: "block element",
			html: "<div>a</div><div>b</div>",
			want: "a\nb",
		},
		{
			name: "inline element (li)",
			html: "<ul><li>a</li><li>b</li></ul>",
			want: "a\nb",
		},
		{
			name: "block code",
			html: "<pre><code>a\nb</code></pre>",
			want: "```\na\nb\n```",
		},
		{
			name: "inline code",
			html: "<code>a</code>",
			want: "`a`",
		},
		{
			name: "quote",
			html: "<blockquote>a\nb</blockquote>",
			want: "> a\n> b",
		},
		{
			name: "br",
			html: "<p>abc<br><br/>d</p>",
			want: "abc\n\nd",
		},
		{
			name: "link with different text",
			html: `<p>a <a href="https://example.com/b">c</a> d</p>`,
			want: "a [c](https://example.com/b) d",
		},
		{
			name: "link with same text",
			html: `<p>a <a href="https://example.com/b">https://example.com/b</a> d</p>`,
			want: "a https://example.com/b d",
		},
		{
			name: "link with no url",
			html: `<p>a <a href="b">c</a> d</p>`,
			want: "a [c](b) d",
		},
		{
			name: "link without href",
			html: `<p>a <a>c</a> d</p>`,
			want: "a c d",
		},
		{
			name: "link without text",
			html: `<p>a <a href="https://example.com/b"></a> d</p>`,
			want: "a https://example.com/b d",
		},
		{
			name: "link without both",
			html: `<p>a <a></a> d</p>`,
			want: "a  d",
		},
		{
			name: "link with non-ascii url, different text",
			html: `<p>a <a href="https://example.com/ä">c</a> d</p>`,
			want: "a [c](<https://example.com/ä>) d",
		},
		{
			name: "link with non-ascii url, same text",
			html: `<p>a <a href="https://example.com/ä">https://example.com/ä</a> d</p>`,
			want: "a <https://example.com/ä> d",
		},
		{
			// 本家の urlRegexFull は `!` を含むので、囲まずにそのまま書く (#3314)。
			name: "link with ! in url, same text",
			html: `<p>a <a href="https://example.com/a!b">https://example.com/a!b</a> d</p>`,
			want: "a https://example.com/a!b d",
		},
		{
			name: "link with ! in url, different text",
			html: `<p>a <a href="https://example.com/a!b">c</a> d</p>`,
			want: "a [c](https://example.com/a!b) d",
		},
		{
			name: "link with ! in url, without text",
			html: `<p>a <a href="https://example.com/a!b"></a> d</p>`,
			want: "a https://example.com/a!b d",
		},
		{
			name: "mention",
			html: `<p>a <a href="https://example.com/@user" class="u-url mention">@user</a> d</p>`,
			want: "a @user@example.com d",
		},
		{
			name: "hashtag without the names of the tags",
			html: `<p>a <a href="https://example.com/tags/a">#a</a> d</p>`,
			want: "a [#a](https://example.com/tags/a) d",
		},
		{
			name: "bold",
			html: "<b>bold</b>",
			want: "**bold**",
		},
		{
			name: "strong",
			html: "<strong>strong</strong>",
			want: "**strong**",
		},
		{
			name: "italic",
			html: "<i>italic</i>",
			want: "<i>italic</i>",
		},
		{
			name: "em",
			html: "<em>emphasis</em>",
			want: "<i>emphasis</i>",
		},
		{
			name: "strikethrough s",
			html: "<s>deleted</s>",
			want: "~~deleted~~",
		},
		{
			name: "strikethrough del",
			html: "<del>deleted</del>",
			want: "~~deleted~~",
		},
		{
			name: "small",
			html: "<small>small text</small>",
			want: "<small>small text</small>",
		},
		{
			name: "h1",
			html: "<h1>heading</h1>",
			want: "【heading】",
		},
		// --- Mastodon固有マークアップ ---
		{
			name: "Mastodon link with invisible/ellipsis spans",
			html: `<a href="https://example.com/very/long/path"><span class="invisible">https://</span><span class="ellipsis">example.com/very/lon</span><span class="">g/path</span></a>`,
			want: "https://example.com/very/long/path",
		},
		{
			name: "Mastodon paragraph with HTML",
			html: `<p>テキスト本文<br />2行目</p>`,
			want: "テキスト本文\n2行目",
		},
		{
			name: "Mastodon mention with h-card span",
			html: `<span class="h-card"><a href="https://remote.example/@user" class="u-url mention">@<span>user</span></a></span>`,
			want: "@user@remote.example",
		},
		{
			name: "Pixelfed br+newline normalization",
			html: "<p>line1<br>\nline2</p>",
			want: "line1\nline2",
		},
		// --- エッジケース ---
		{
			name: "empty string",
			html: "",
			want: "",
		},
		{
			name: "plain text only",
			html: "hello world",
			want: "hello world",
		},
		{
			name: "nested formatting",
			html: "<p><b>bold <i>and italic</i></b></p>",
			want: "**bold <i>and italic</i>**",
		},
		{
			name: "multiple paragraphs with links",
			html: `<p>Check <a href="https://example.com">example.com</a></p><p>Done.</p>`,
			want: "Check [example.com](https://example.com)\n\nDone.",
		},
		// --- #362 回帰テスト: drop-in 互換報告で DB に残っていた実データ ---
		{
			name: "#362 p class=quote-inline with RE: prefix + mastodon ellipsis link",
			html: `<p class="quote-inline">RE: <a href="https://example.com/notes/x" target="_blank" rel="nofollow noopener" translate="no"><span class="invisible">https://</span><span class="ellipsis">example.com/notes</span><span class="invisible">/x</span></a></p><p>replied body</p>`,
			want: "RE: https://example.com/notes/x\n\nreplied body",
		},
		{
			name: "#362 h-card mention followed by body text",
			html: `<p><span class="h-card"><a class="u-url mention" href="https://remote.example/@alice">@<span>alice</span></a></span> hello body</p>`,
			want: "@alice@remote.example hello body",
		},
		{
			name: "#362 consecutive <br /> in paragraph",
			html: `<p>line1<br />line2<br />line3</p>`,
			want: "line1\nline2\nline3",
		},
		{
			name: "#362 <span> only wrapper inside <p>",
			html: `<p><span>just text in span</span></p>`,
			want: "just text in span",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FromHTML(tt.html)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestFromHTMLWithoutQuoteInline: for a note whose quote is attached, the
// first top-level `.quote-inline` holding a link is dropped (upstream
// 2026.11.0 #18063, #4164). FromHTML keeps it (#362).
func TestFromHTMLWithoutQuoteInline(t *testing.T) {
	const quote = `<p class="quote-inline">RE: <a href="https://example.com/notes/id">https://example.com/notes/id</a></p><p>Note Content</p>`
	tests := []struct {
		name string
		html string
		want string
	}{
		{name: "quote", html: quote, want: "Note Content"},
		{
			name: "real mastodon toot",
			html: `<p class="quote-inline">RE: <a href="https://remote.example/@alice/117512985585506708" target="_blank" rel="nofollow noopener" translate="no"><span class="invisible">https://</span><span class="ellipsis">remote.example/@alice/11</span><span class="invisible">7512985585506708</span></a></p><p>ここに引用先を挿入</p>`,
			want: "ここに引用先を挿入",
		},
		{name: "class among others", html: `<p class="x quote-inline">RE: <a href="https://example.com/n">u</a></p><p>body</p>`, want: "body"},
		{name: "only the first one", html: `<p class="quote-inline">RE: <a href="https://example.com/a">a</a></p><p class="quote-inline">RE: <a href="https://example.com/b">b</a></p><p>body</p>`, want: "RE: [b](https://example.com/b)\n\nbody"},
		{name: "without a link it stays", html: `<p class="quote-inline">RE: nothing</p><p>body</p>`, want: "RE: nothing\n\nbody"},
		{name: "nested deeper it stays", html: `<div><p class="quote-inline">RE: <a href="https://example.com/n">u</a></p></div><p>body</p>`, want: "RE: [u](https://example.com/n)\n\nbody"},
		{name: "no quote-inline", html: `<p>plain</p>`, want: "plain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, FromHTMLWithoutQuoteInline(tt.html))
		})
	}
	assert.Equal(t, "RE: https://example.com/notes/id\n\nNote Content", FromHTML(quote))
}

// Only a link whose text is one of the given Hashtag names becomes a bare
// hashtag, as upstream MfmService.fromHtml does with hashtagNames.
func TestFromHTML_HashtagNames(t *testing.T) {
	tests := []struct {
		name  string
		html  string
		names []string
		want  string
	}{
		{name: "named tag", html: `<a href="https://e.example/tags/a">#a</a>`, names: []string{"#a"}, want: "#a"},
		{name: "case and width are ignored", html: `<a href="https://e.example/tags/go">#<span>GoLang</span></a>`, names: []string{"#ｇｏｌａｎｇ"}, want: "#GoLang"},
		{name: "issue link keeps its url", html: `<a href="https://git.example/i/123">#123</a>`, names: []string{"#a"}, want: "[#123](https://git.example/i/123)"},
		{name: "tag that starts with @", html: `<a href="https://e.example/t">@x</a>`, names: []string{"@x"}, want: "@x"},
		{name: "without href it is text", html: `<a>#a</a>`, names: []string{"#a"}, want: "#a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, FromHTML(tt.html, tt.names...))
			assert.Equal(t, tt.want, FromHTMLWithoutQuoteInline(tt.html, tt.names...))
		})
	}
}
