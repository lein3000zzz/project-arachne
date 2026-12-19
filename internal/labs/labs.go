// Package labs keeps users' labs: topics, the sources their material comes
// from, and which pages of the shared base those sources brought in. A lab
// holds no pages of its own.
package labs

import (
	"errors"
	"time"
)

var (
	// Also what another user's lab is: whether it exists is not theirs to know.
	ErrNotFound     = errors.New("no such lab")
	ErrNameTaken    = errors.New("you already have a lab with that name")
	ErrSourceExists = errors.New("the lab already has that source")
	ErrInvalid      = errors.New("invalid lab request")
	ErrInvalidWatch = errors.New("watch_hours must be 0, 24, 168, or 720")
)

const (
	WatchOff     = 0
	WatchDaily   = 24
	WatchWeekly  = 168
	WatchMonthly = 720
)

func ValidWatchHours(hours int) bool {
	switch hours {
	case WatchOff, WatchDaily, WatchWeekly, WatchMonthly:
		return true
	default:
		return false
	}
}

type Lab struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Topic     string    `json:"topic"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Sources   int       `json:"sources"`
	// Fetched successfully; placeholders and failed fetches are not counted.
	Pages int `json:"pages"`
	// Of those, turned down on review before indexing.
	SetAside int `json:"set_aside"`
	// The external search engines research may use for this lab.
	Engines     []string   `json:"engines"`
	WatchHours  int        `json:"watch_hours"`
	WatchLastAt *time.Time `json:"watch_last_at,omitempty"`
	WatchNextAt *time.Time `json:"watch_next_at,omitempty"`
	Protocol    Protocol   `json:"protocol,omitzero"`
}

type DueWatch struct {
	ID         string
	OwnerID    string
	WatchHours int
}

const (
	KindLink = "link"
	// Found by the model searching the web while gathering, before research
	// replaced it.
	KindSearch = "search"
	// Taken from what one of the lab's documents links to or cites.
	KindReference = "reference"
	// A file the user uploaded; its address is package uploads'.
	KindUpload = "upload"
	// A work research found and chose to read.
	KindResearch = "research"
)

type Source struct {
	ID    string `json:"id"`
	LabID string `json:"lab_id"`
	Kind  string `json:"kind"`
	URL   string `json:"url"`
	// A preset (site, section, anywhere) or a URL prefix, as runs.Request takes it.
	Scope     string    `json:"scope"`
	MaxDepth  int       `json:"max_depth"`
	MaxLinks  int       `json:"max_links"`
	CreatedAt time.Time `json:"created_at"`
	Pages     int       `json:"pages"`
	// The source's latest crawl, when it has had one.
	LastRunID string `json:"last_run_id,omitempty"`
	// For a search source: the query that found it, the engines that returned
	// it, and the model's reason for taking it.
	Query       string   `json:"query,omitempty"`
	Engines     []string `json:"engines,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	GatheringID string   `json:"gathering_id,omitempty"`
	// For a reference source: the document that cites it, and how.
	CitedBy  string `json:"cited_by,omitempty"`
	Citation string `json:"citation,omitempty"`
	// For an uploaded file: its name as uploaded.
	Filename string `json:"filename,omitempty"`
}

type Page struct {
	URL       string     `json:"url"`
	Title     string     `json:"title"`
	Status    int        `json:"status"`
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
	// The review before indexing, when there was one.
	Review *PageReview `json:"review,omitempty"`
}

// Document is a page of the lab that links to or cites other works. Its
// references are offered, never followed: the user picks which to add.
type Document struct {
	URL        string      `json:"url"`
	Title      string      `json:"title"`
	References []Reference `json:"references"`
}

type Reference struct {
	URL   string `json:"url"`
	Label string `json:"label"`
	// The lab has it already, as a source or a page.
	InLab bool `json:"in_lab"`
}

// Cited names one reference of one of the lab's documents.
type Cited struct {
	Document string `json:"document"`
	URL      string `json:"url"`
}

type PageReview struct {
	Decision   string   `json:"decision"`
	Reasons    []string `json:"reasons"`
	Summary    string   `json:"summary"`
	Unreviewed bool     `json:"unreviewed,omitempty"`
}
