package discord_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	dc "github.com/disgoorg/disgo/discord"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/discord"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

// keeper keeps the pictures the router downloads.
type keeper struct{ kept []string }

func (k *keeper) KeepInbound(id, filename string, _ []byte) error {
	k.kept = append(k.kept, id+" "+filename)
	return nil
}

// echo answers with what the agent was asked.
type echo struct{ seen []agent.Request }

func (e *echo) Reply(_ context.Context, msg agent.Request) agent.Reply {
	e.seen = append(e.seen, msg)
	return agent.Reply{Messages: []string{"ok"}, Outcome: agent.OutcomeReply}
}

func TestRouterKeepsInboundPicturesAsIds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if _, err := w.Write(tooltest.JPEG(3, 3)); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	}))
	defer gone.Close()
	kind := "image/jpeg"
	keep := &keeper{}
	res := &echo{}
	r := &discord.Router{Sender: &fakeSender{}, Responder: res, Log: slog.New(slog.DiscardHandler), Inbox: keep}
	r.Handle(t.Context(), &dc.Message{
		ChannelID: 5, ID: 6,
		Author: dc.User{ID: 9},
		Attachments: []dc.Attachment{
			{ID: 555, URL: srv.URL + "/a.jpg", Filename: "a.jpg", ContentType: &kind},
			{ID: 556, URL: gone.URL + "/b.jpg", Filename: "b.jpg"},
			{ID: 557, URL: srv.URL + "/c.pdf", Filename: "c.pdf"},
		},
	})
	want := []string{"[image: 555]", "[attachment: b.jpg]", "[attachment: c.pdf]"}
	if len(res.seen) != 1 || !slices.Equal(res.seen[0].Attachments, want) {
		t.Fatalf("attachments %v, want %v", res.seen, want)
	}
	if len(keep.kept) != 1 || keep.kept[0] != "555 a.jpg" || hits.Load() != 1 {
		t.Errorf("kept %v after %d downloads; only the picture is fetched", keep.kept, hits.Load())
	}
	if strings.Contains(strings.Join(res.seen[0].Attachments, " "), srv.URL) {
		t.Error("a URL reached the model")
	}
}
