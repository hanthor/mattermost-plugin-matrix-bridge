package e2e

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/matrix-org/complement/b"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestFiles sends every kind of file across in both directions and compares
// the bytes that arrive.
func TestFiles(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	alice := h.NewMatrixUser("alice")
	channel := h.CreateChannel("files", "Files")
	roomID := h.CreateMappedRoom(alice, channel.Id, "Files")

	wav := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00"), make([]byte, 64)...)
	big := bytes.Repeat([]byte("0123456789abcdef"), 5<<16) // 5 MiB
	files := []struct {
		name, mime, msgtype string
		data                []byte
	}{
		{"voice.wav", "audio/wav", "m.audio", wav},
		{"clip.mp4", "video/mp4", "m.video", []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")},
		{"report final (2).pdf", "application/pdf", "m.file", []byte("%PDF-1.4 test")},
		{"żółć 日本.txt", "text/plain", "m.file", []byte("names in any script")},
		{"big.bin", "application/octet-stream", "m.file", big},
	}

	t.Run("one post with several files", func(t *testing.T) {
		var ids []string
		for _, f := range files {
			up, _, err := h.Admin.UploadFile(ctx, f.data, channel.Id, f.name)
			require.NoError(t, err, f.name)
			ids = append(ids, up.FileInfos[0].Id)
		}
		_, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Everything at once", FileIds: ids})
		require.NoError(t, err)
		WaitForMatrixMessage(t, alice, roomID, "Everything at once")
		for _, f := range files {
			ev := WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
				return ev.Get("content.body").Str == f.name && ev.Get("content.url").Exists()
			})
			assert.Equal(t, f.msgtype, ev.Get("content.msgtype").Str, f.name)
			assert.Equal(t, h.GhostUserID(h.AdminUser.Id), ev.Get("sender").Str)
			assert.EqualValues(t, len(f.data), ev.Get("content.info.size").Int(), f.name)
			data, _ := alice.DownloadContentAuthenticated(t, ev.Get("content.url").Str)
			assert.True(t, bytes.Equal(f.data, data), "%s arrives unchanged", f.name)
		}
	})

	t.Run("a file without any text", func(t *testing.T) {
		up, _, err := h.Admin.UploadFile(ctx, []byte("alone"), channel.Id, "alone.txt")
		require.NoError(t, err)
		_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, FileIds: []string{up.FileInfos[0].Id}})
		require.NoError(t, err)
		WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool { return ev.Get("content.body").Str == "alone.txt" })
	})

	t.Run("a file in a thread stays in the thread", func(t *testing.T) {
		root, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Thread with a file"})
		require.NoError(t, err)
		rootEvent := WaitForMatrixMessage(t, alice, roomID, "Thread with a file").Get("event_id").Str
		up, _, err := h.Admin.UploadFile(ctx, []byte("threaded"), channel.Id, "threaded.txt")
		require.NoError(t, err)
		_, _, err = h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, RootId: root.Id, Message: "here", FileIds: []string{up.FileInfos[0].Id}})
		require.NoError(t, err)
		ev := WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool { return ev.Get("content.body").Str == "threaded.txt" })
		assert.Equal(t, rootEvent, ev.Get("content.m\\.relates_to.event_id").Str, "%s", ev.Raw)
	})

	t.Run("deleting a post removes its files from Matrix", func(t *testing.T) {
		up, _, err := h.Admin.UploadFile(ctx, []byte("regret"), channel.Id, "regret.txt")
		require.NoError(t, err)
		post, _, err := h.Admin.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: "Regretted", FileIds: []string{up.FileInfos[0].Id}})
		require.NoError(t, err)
		ids := []string{
			WaitForMatrixMessage(t, alice, roomID, "Regretted").Get("event_id").Str,
			WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool { return ev.Get("content.body").Str == "regret.txt" }).Get("event_id").Str,
		}
		_, err = h.Admin.DeletePost(ctx, post.Id)
		require.NoError(t, err)
		for _, id := range ids {
			WaitForMatrixEvent(t, alice, roomID, func(ev gjson.Result) bool {
				return ev.Get("type").Str == "m.room.redaction" && ev.Get("redacts").Str == id
			})
		}
	})

	t.Run("files from Matrix", func(t *testing.T) {
		for _, f := range files {
			mxc := alice.UploadContent(t, f.data, f.name, f.mime)
			alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{
				"msgtype": f.msgtype, "body": f.name, "url": mxc, "info": map[string]interface{}{"mimetype": f.mime, "size": len(f.data)},
			}})
		}
		captioned := alice.UploadContent(t, []byte("captioned"), "cat.txt", "text/plain")
		alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{
			"msgtype": "m.file", "body": "Look at this cat", "filename": "cat.txt", "url": captioned, "info": map[string]interface{}{"mimetype": "text/plain"},
		}})
		arrived := func(name string) (*model.Post, *model.FileInfo) {
			var info *model.FileInfo
			post := WaitForPost(t, h.Admin, channel.Id, "the file "+name, func(p *model.Post) bool {
				if p.GetProp("from_matrix") == nil {
					return false
				}
				infos, _, err := h.Admin.GetFileInfosForPost(ctx, p.Id, "")
				if err != nil {
					return false
				}
				for _, i := range infos {
					if i.Name == name {
						info = i
						return true
					}
				}
				return false
			})
			return post, info
		}
		for _, f := range files {
			_, info := arrived(f.name)
			data := DownloadFile(t, h.Admin, info.Id)
			assert.True(t, bytes.Equal(f.data, data), "%s arrives unchanged", f.name)
		}
		post, _ := arrived("cat.txt")
		assert.Equal(t, "Look at this cat", post.Message, "the caption comes along")
	})

	t.Run("a file sent in reply deep in a thread", func(t *testing.T) {
		root := SendMatrixText(t, alice, roomID, "Root of a deep thread")
		rootPost := WaitForPostWithMessage(t, h.Admin, channel.Id, "Root of a deep thread")
		thread := func(inReplyTo string) map[string]interface{} {
			return map[string]interface{}{"rel_type": "m.thread", "event_id": root, "m.in_reply_to": map[string]interface{}{"event_id": inReplyTo}}
		}
		reply := alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{"msgtype": "m.text", "body": "first reply", "m.relates_to": thread(root)}})
		WaitForPostWithMessage(t, h.Admin, channel.Id, "first reply")
		alice.SendEventSynced(t, roomID, b.Event{Type: "m.room.message", Content: map[string]interface{}{
			"msgtype": "m.file", "body": "deep.txt", "url": alice.UploadContent(t, []byte("deep"), "deep.txt", "text/plain"), "m.relates_to": thread(reply),
		}})
		WaitForPost(t, h.Admin, channel.Id, "the file in the thread", func(p *model.Post) bool { return p.RootId == rootPost.Id && len(p.FileIds) == 1 })
	})
}

// TestBusyChannel has several people write at once on both sides. Nothing may be
// lost, doubled or reordered.
func TestBusyChannel(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	const people, each = 4, 25

	owner := h.NewMatrixUser("owner")
	channel := h.CreateChannel("busy", "Busy")
	roomID := h.CreateMappedRoom(owner, channel.Id, "Busy")

	done := make(chan error, 2*people)
	for n := 0; n < people; n++ {
		user, cl := h.CreateMattermostUser(fmt.Sprintf("writer%d", n))
		_, _, err := h.Admin.AddChannelMember(ctx, channel.Id, user.Id)
		require.NoError(t, err)
		matrixUser := h.NewMatrixUser(fmt.Sprintf("typist%d", n))
		matrixUser.MustJoinRoom(t, roomID, nil)
		go func() {
			for i := 0; i < each; i++ {
				if _, _, err := cl.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: fmt.Sprintf("mm-%d-%02d", n, i)}); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		go func() {
			for i := 0; i < each; i++ {
				res := matrixUser.Do(t, "PUT", []string{"_matrix", "client", "v3", "rooms", roomID, "send", "m.room.message", fmt.Sprintf("busy-%d-%d", n, i)},
					withJSON(t, map[string]any{"msgtype": "m.text", "body": fmt.Sprintf("mx-%d-%02d", n, i)}))
				_ = res.Body.Close()
				if res.StatusCode != 200 {
					done <- fmt.Errorf("sending to Matrix: %s", res.Status)
					return
				}
			}
			done <- nil
		}()
	}
	for i := 0; i < 2*people; i++ {
		require.NoError(t, <-done)
	}

	check := func(side, prefix string, read func() []string) {
		t.Helper()
		var got []string
		complete := TryFor(2*bridgeTimeout, func() bool {
			got = got[:0]
			for _, m := range read() {
				if strings.HasPrefix(m, prefix) {
					got = append(got, m)
				}
			}
			return len(got) >= people*each
		})
		require.True(t, complete, "%d of %d messages reached %s", len(got), people*each, side)
		next := map[string]int{}
		for _, m := range got {
			who, number := m[:len(prefix)+1], m[len(prefix)+2:]
			require.Equal(t, fmt.Sprintf("%02d", next[who]), number, "%s in %s is in order and not doubled", who, side)
			next[who]++
		}
	}
	check("Matrix", "mm-", func() []string { return roomTexts(t, owner, roomID) })
	check("Mattermost", "mx-", func() []string {
		posts, _, err := h.Admin.GetPostsForChannel(ctx, channel.Id, 0, 200, "", false, false)
		if err != nil {
			return nil
		}
		more, _, err := h.Admin.GetPostsForChannel(ctx, channel.Id, 1, 200, "", false, false)
		if err != nil {
			return nil
		}
		// A post that arrives between the two reads pushes one from the first page
		// to the second. That is the same post, not a doubled message.
		seen := map[string]bool{}
		var out []string
		for _, list := range []*model.PostList{posts, more} {
			for _, id := range list.Order {
				if seen[id] {
					continue
				}
				seen[id] = true
				out = append([]string{list.Posts[id].Message}, out...)
			}
		}
		return out
	})
}

// TestBurst writes to one channel much faster than the bridge can send to
// Matrix. Every message arrives once, in the order it was written.
func TestBurst(t *testing.T) {
	h := NewHarness(t)
	ctx := context.Background()
	const people, each = 6, 100

	reader := h.NewMatrixUser("reader")
	channel := h.CreateChannel("burst", "Burst")
	roomID := h.CreateMappedRoom(reader, channel.Id, "Burst")

	var writers sync.WaitGroup
	failed := make(chan error, people)
	for n := range people {
		user, cl := h.CreateMattermostUser(fmt.Sprintf("burst%d", n))
		_, _, err := h.Admin.AddChannelMember(ctx, channel.Id, user.Id)
		require.NoError(t, err)
		writers.Go(func() {
			for i := range each {
				if _, _, err := cl.CreatePost(ctx, &model.Post{ChannelId: channel.Id, Message: fmt.Sprintf("burst-%d-%03d", n, i)}); err != nil {
					failed <- err
					return
				}
			}
		})
	}
	writers.Wait()
	close(failed)
	require.NoError(t, <-failed)

	var got []string
	WaitFor(t, 4*bridgeTimeout, "the whole burst to reach Matrix", func() bool {
		got = got[:0]
		for _, text := range roomTexts(t, reader, roomID) {
			if strings.HasPrefix(text, "burst-") {
				got = append(got, text)
			}
		}
		return len(got) >= people*each
	})
	next := map[string]int{}
	for _, text := range got {
		who, number := text[:len("burst-0")], text[len("burst-0-"):]
		require.Equal(t, fmt.Sprintf("%03d", next[who]), number, "%s is in order and not doubled", who)
		next[who]++
	}
}
