package searchapi

import (
	"context"
	"errors"
	"strings"
	"time"
	"web-crawler/internal/atlas"
	"web-crawler/internal/auth"
	"web-crawler/internal/bookmarks"
	"web-crawler/internal/labs"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bookmarkView struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	TargetID   string    `json:"target_id"`
	Title      string    `json:"title"`
	URL        string    `json:"url,omitempty"`
	Note       string    `json:"note,omitempty"`
	Collection string    `json:"collection,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

func bookmarkViewOf(b bookmarks.Bookmark) bookmarkView {
	return bookmarkView{
		ID:         b.ID.String(),
		Kind:       b.Kind,
		TargetID:   b.TargetID,
		Title:      b.Title,
		URL:        b.URL,
		Note:       b.Note,
		Collection: b.Collection,
		CreatedAt:  b.CreatedAt,
	}
}

// ---- list_bookmarks ----

type listBookmarksInput struct {
	Kind       string `json:"kind,omitempty" jsonschema:"optional bookmark kind filter: topic, source, claim, or thread"`
	Collection string `json:"collection,omitempty" jsonschema:"optional personal collection filter (separate from canonical agent #tags)"`
}

type listBookmarksOutput struct {
	Bookmarks   []bookmarkView `json:"bookmarks"`
	Collections []string       `json:"collections"`
}

func (t *mcpTools) listBookmarks(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in listBookmarksInput) (listBookmarksOutput, error) {
	if t.bookmarks == nil || t.bookmarks.service == nil {
		return listBookmarksOutput{}, errors.New("bookmarks are not available")
	}

	runCtx, cancel := context.WithTimeout(ctx, t.bookmarks.reqTimeout())
	defer cancel()

	items, err := t.bookmarks.service.List(runCtx, user.ID, strings.TrimSpace(in.Kind), strings.TrimSpace(in.Collection))
	if err != nil {
		return listBookmarksOutput{}, t.bookmarksFailed("list", err)
	}

	cols, err := t.bookmarks.service.Collections(runCtx, user.ID)
	if err != nil {
		return listBookmarksOutput{}, t.bookmarksFailed("collections", err)
	}
	if cols == nil {
		cols = []string{}
	}

	views := make([]bookmarkView, len(items))
	for i, item := range items {
		views[i] = bookmarkViewOf(item)
	}

	return listBookmarksOutput{
		Bookmarks:   views,
		Collections: cols,
	}, nil
}

// ---- save_bookmark ----

type saveBookmarkInput struct {
	Kind       string `json:"kind" jsonschema:"bookmark kind: topic, source, claim, or thread"`
	TargetID   string `json:"target_id" jsonschema:"target identifier (topic, claim, or thread UUID, or source URL)"`
	Title      string `json:"title,omitempty" jsonschema:"optional display title for the saved item"`
	URL        string `json:"url,omitempty" jsonschema:"optional source or deep-link URL"`
	Collection string `json:"collection,omitempty" jsonschema:"optional personal collection folder (separate from canonical agent #tags)"`
	Note       string `json:"note,omitempty" jsonschema:"optional personal note attached to the bookmark"`
}

func (t *mcpTools) saveBookmark(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in saveBookmarkInput) (bookmarkView, error) {
	if t.bookmarks == nil || t.bookmarks.service == nil {
		return bookmarkView{}, errors.New("bookmarks are not available")
	}

	runCtx, cancel := context.WithTimeout(ctx, t.bookmarks.reqTimeout())
	defer cancel()

	saved, err := t.bookmarks.service.Save(runCtx, user.ID, bookmarks.SaveRequest{
		Kind:       in.Kind,
		TargetID:   in.TargetID,
		Title:      in.Title,
		URL:        in.URL,
		Collection: in.Collection,
		Note:       in.Note,
	})
	if err != nil {
		return bookmarkView{}, t.bookmarksFailed("save", err)
	}

	return bookmarkViewOf(saved), nil
}

// ---- topic_backlinks ----

type topicBacklinksInput struct {
	Topic string `json:"topic" jsonschema:"the topic/lab UUID to compute automatic Zettelkasten backlinks for, from list_labs"`
}

func (t *mcpTools) topicBacklinks(ctx context.Context, user auth.User, _ *mcp.CallToolRequest, in topicBacklinksInput) (topicBacklinksResponse, error) {
	if t.atlas == nil || t.atlas.atlas == nil {
		return topicBacklinksResponse{}, errors.New("atlas is not available on this server")
	}

	topicID, ok := parseID(strings.TrimSpace(in.Topic))
	if !ok {
		return topicBacklinksResponse{}, labs.ErrNotFound
	}
	topicUUID, err := uuid.Parse(topicID)
	if err != nil {
		return topicBacklinksResponse{}, labs.ErrNotFound
	}

	runCtx, cancel := context.WithTimeout(ctx, atlasTimeout)
	defer cancel()

	graph, err := t.atlas.atlas.Graph(runCtx, user.ID, atlas.AtlasFilter{})
	if err != nil {
		return topicBacklinksResponse{}, t.atlasFailed(err)
	}

	found := false
	for _, n := range graph.Nodes {
		if n.Kind == atlas.NodeTopic && strings.EqualFold(n.TopicID, topicID) {
			found = true
			break
		}
	}
	if !found {
		return topicBacklinksResponse{}, labs.ErrNotFound
	}

	backlinks := atlas.BacklinksForTopic(graph, topicUUID)
	if backlinks == nil {
		backlinks = []atlas.TopicBacklink{}
	}

	return topicBacklinksResponse{
		TopicID:   topicID,
		Backlinks: backlinks,
	}, nil
}

func (t *mcpTools) bookmarksFailed(op string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	_, msg := t.bookmarks.mapError(op, err)
	return errors.New(msg)
}
