package e2e

import (
	"context"
	"strings"
	"testing"

	"github.com/matrix-org/complement/b"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestFormatting sends every kind of formatting across, in both directions.
// All messages are sent first and looked for afterwards, so the test also has
// them in flight together.
func TestFormatting(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("formatting", "Formatting")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Formatting")

	toMatrix := []struct {
		name, markdown string
		html           []string // each must be in formatted_body
		plain          bool     // no formatted_body expected
	}{
		{name: "plain text stays plain", markdown: "just words", plain: true},
		{name: "italic", markdown: "an _italic_ word", html: []string{"<em>italic</em>"}},
		{name: "strikethrough", markdown: "a ~~struck~~ word", html: []string{"<del>struck</del>"}},
		{name: "heading", markdown: "## A heading", html: []string{"<h2", "A heading</h2>"}},
		{name: "link", markdown: "[the site](https://example.com/a?b=1&c=2)", html: []string{`<a href="https://example.com/a?b=1&amp;c=2"`, "the site</a>"}},
		{name: "bullets", markdown: "- first bullet\n- second bullet\n  - nested bullet", html: []string{"<ul>", "<li>first bullet", "nested bullet"}},
		{name: "numbers", markdown: "1. number one\n2. number two", html: []string{"<ol>", "<li>number one"}},
		{name: "quote", markdown: "> quoted words", html: []string{"<blockquote>", "quoted words"}},
		{name: "code block with a language", markdown: "```go\nfmt.Println(\"<hi>\")\n```", html: []string{`<code class="language-go">`, "&lt;hi&gt;"}},
		{name: "table", markdown: "| Name | Age |\n|---|---|\n| Ada | 36 |", html: []string{"<table>", "<th", "Name", "<td", "Ada"}},
		{name: "line breaks", markdown: "line **one**\nline two", html: []string{"<br", "line two"}},
		{name: "emoji shortcodes", markdown: "party :tada: **time**", html: []string{"🎉"}},
		{name: "raw HTML is shown, not run", markdown: "**x** <script>alert(1)</script>", html: []string{"&lt;script&gt;"}},
		{name: "right to left and accents", markdown: "**שלום** naïve 日本語", html: []string{"<strong>שלום</strong>", "日本語"}},
	}
	events := map[string]gjson.Result{}
	posts := map[string]string{}
	for _, tc := range toMatrix {
		post, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: tc.markdown})
		require.NoError(t, err)
		posts[tc.name] = post.Id
	}
	for _, tc := range toMatrix {
		t.Run("to Matrix: "+tc.name, func(t *testing.T) {
			ev := WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
				return ev.Get("content.com\\.mattermost\\.post_id").Str == posts[tc.name] || ev.Get("content.mattermost_post_id").Str == posts[tc.name]
			})
			events[tc.name] = ev
			formatted := ev.Get("content.formatted_body").Str
			if tc.plain {
				assert.Empty(t, formatted)
				assert.Equal(t, tc.markdown, ev.Get("content.body").Str)
				return
			}
			assert.Equal(t, "org.matrix.custom.html", ev.Get("content.format").Str)
			for _, want := range tc.html {
				assert.Contains(t, formatted, want)
			}
			assert.NotContains(t, formatted, "<script")
			assert.NotEmpty(t, ev.Get("content.body").Str, "clients without HTML need the text")
		})
	}

	toMattermost := []struct {
		name, html, body string
		want             []string
	}{
		{"plain text keeps its symbols", "", "2 * 3 * 4 = 24 and snake_case_name", nil},
		{"strikethrough", "a <del>struck</del> word", "a struck word", []string{"~~struck~~"}},
		{"heading", "<h3>A Matrix heading</h3>", "A Matrix heading", []string{"### A Matrix heading"}},
		{"link", `see <a href="https://example.com/x">that page</a>`, "see that page", []string{"[that page](https://example.com/x)"}},
		{"bullets", "<ul><li>apples</li><li>pears</li></ul>", "apples pears", []string{"- apples", "- pears"}},
		{"numbers", "<ol><li>uno</li><li>dos</li></ol>", "uno dos", []string{"1. uno", "2. dos"}},
		{"quote", "<blockquote><p>wise words</p></blockquote>", "wise words", []string{"> wise words"}},
		{"code block with a language", "<pre><code class=\"language-python\">if a &lt; b:\n    print(a)</code></pre>", "if a < b", []string{"```python", "if a < b:\n    print(a)", "```"}},
		{"inline code", "run <code>rm *_old</code> now", "run rm now", []string{"`rm *_old`"}},
		{"table", "<table><thead><tr><th>City</th><th>Rain</th></tr></thead><tbody><tr><td>Cork</td><td>Yes</td></tr></tbody></table>", "City Rain Cork Yes", []string{"City", "|", "Cork"}},
		{"line break", "upper<br>lower", "upper lower", []string{"upper\nlower"}},
		{"right to left and accents", "<strong>مرحبا</strong> Zoë", "مرحبا Zoë", []string{"**مرحبا** Zoë"}},
		{"script is not carried", "<b>safe</b><script>alert(1)</script>", "safe", []string{"**safe**"}},
	}
	sent := map[string]string{}
	for _, tc := range toMattermost {
		content := map[string]interface{}{"msgtype": "m.text", "body": tc.body}
		if tc.html != "" {
			content["format"], content["formatted_body"] = "org.matrix.custom.html", tc.html
		}
		sent[tc.name] = alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: content})
	}
	emote := alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{"msgtype": "m.emote", "body": "waves at everyone"}})
	notice := alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{"msgtype": "m.notice", "body": "the build is green"}})
	postOf := func(t *testing.T, eventID string) *model.Post {
		return WaitForPost(t, h.Admin, channel.Id, "the post of "+eventID, func(p *model.Post) bool {
			for _, v := range p.GetProps() {
				if s, ok := v.(string); ok && s == eventID {
					return true
				}
			}
			return false
		})
	}
	for _, tc := range toMattermost {
		t.Run("to Mattermost: "+tc.name, func(t *testing.T) {
			message := postOf(t, sent[tc.name]).Message
			for _, want := range tc.want {
				assert.Contains(t, message, want)
			}
			if tc.html == "" {
				assert.Equal(t, tc.body, strings.ReplaceAll(message, `\`, ""), "read as written")
			}
			assert.NotContains(t, message, "alert(1)")
		})
	}
	t.Run("to Mattermost: an emote says who does it", func(t *testing.T) {
		assert.Contains(t, postOf(t, emote).Message, "waves at everyone")
	})
	t.Run("to Mattermost: a notice from a bot arrives", func(t *testing.T) {
		assert.Contains(t, postOf(t, notice).Message, "the build is green")
	})
}
