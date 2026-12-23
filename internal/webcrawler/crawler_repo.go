package webcrawler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"web-crawler/internal/appconfig"
	"web-crawler/internal/documents"
	"web-crawler/internal/domain/config"
	"web-crawler/internal/domain/data"
	"web-crawler/internal/networker"
	"web-crawler/internal/networker/sugaredworker"
	"web-crawler/internal/pageparser"
	"web-crawler/internal/parser"
	"web-crawler/internal/processor"
	"web-crawler/internal/robots"
	"web-crawler/internal/tika"
	"web-crawler/internal/urlnorm"
	"web-crawler/internal/webcrawler/cache"
	"web-crawler/internal/webcrawler/runstates"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

type CrawlerRepo struct {
	logger          *zap.SugaredLogger
	parser          parser.Parser
	networker       networker.Networker
	extraWorker     sugaredworker.SugaredWorker
	cachePages      cache.CachedStorage
	cacheRobots     cache.CachedStorage
	robots          *robots.Checker
	exclude         []*regexp.Regexp
	runStateManager runstates.RunStateManager
	documents       documents.Sink
	runs            RunRecorder
	settings        appconfig.Config
	docs            DocumentReader

	cfg     *CrawlerConfig
	workers sync.WaitGroup
}

func NewCrawlerRepo(
	logger *zap.SugaredLogger,
	pageParser parser.Parser,
	networker networker.Networker,
	extraWorker sugaredworker.SugaredWorker,
	cachePages cache.CachedStorage,
	cacheRobots cache.CachedStorage,
	runStateManager runstates.RunStateManager,
	documentSink documents.Sink,
	runs RunRecorder,
	settings appconfig.Config,
) *CrawlerRepo {
	return &CrawlerRepo{
		logger:          logger,
		parser:          pageParser,
		networker:       networker,
		extraWorker:     extraWorker,
		cachePages:      cachePages,
		cacheRobots:     cacheRobots,
		robots:          robots.NewChecker(logger, networker, cacheRobots, settings.Crawler.RobotsAgent(), settings.Cache.RobotsTTL.Std()),
		exclude:         compileExclude(settings.Crawler.Exclude),
		runStateManager: runStateManager,
		documents:       documentSink,
		runs:            runs,
		settings:        settings,
	}
}

// DocumentReader turns a document - a PDF, an Office file, an EPUB, a scan -
// into text; nil leaves documents unread.
type DocumentReader interface {
	Read(ctx context.Context, body []byte, contentType string) (tika.Document, error)
}

// ReadsDocuments lets runs of lab sources read a document at their start URL.
func (repo *CrawlerRepo) ReadsDocuments(r DocumentReader) *CrawlerRepo {
	repo.docs = r
	return repo
}

func (repo *CrawlerRepo) StartCrawler(cfg *CrawlerConfig) {
	repo.cfg = cfg

	for range repo.cfg.WorkersNumber {
		repo.workers.Add(1)
		go repo.crawlWorker(repo.cfg.TaskConsumerChan, repo.cfg.SaverChan)
	}
}

func (repo *CrawlerRepo) crawlWorker(tcChan <-chan *config.Task, saverChan chan<- *data.PageData) {
	defer repo.workers.Done()

	repo.logger.Infof("Started crawlWorker")

	for task := range tcChan {
		repo.handleTask(task, saverChan)
	}
}

// A task started this often without being done took the crawler down every
// time - a page that blows up a parser - and the queue would keep redelivering
// it. It is given up and the run goes on.
const maxTaskAttempts = 3

// How long a task given back waits to be tried again. The attempts above are
// few: tried again at once, they would all go in one short outage.
const taskRetryDelay = 5 * time.Minute

// handleTask completes a task only once its work is fully done, including queueing
// every link it found: completion counts it down and acks it, and an acked task is
// never redelivered.
func (repo *CrawlerRepo) handleTask(task *config.Task, saverChan chan<- *data.PageData) {
	task.EnsureID()

	state, known := repo.taskState(task)

	switch {
	case known && (state.Done || !state.RunActive):
		task.Ack()
		return
	case known && state.Attempts > maxTaskAttempts:
		repo.logger.Errorw("A page took the crawler down on every attempt; it is skipped", "url", task.URL, "runID", task.Run.ID,
			"attempts", state.Attempts-1)
		repo.completeTask(task, startNote(task, "the page took the crawler down on every attempt"))

		return
	}

	err := repo.processTask(task, saverChan)

	note := ""

	switch {
	case errors.Is(err, ErrChildrenNotSent):
		repo.logger.Warnw("Links of a page were not queued; leaving the task for redelivery", "url", task.URL, "error", err)
		task.Nak(taskRetryDelay)

		return
	case errors.Is(err, ErrNotAllowedByRobots):
		note = startNote(task, RobotsNote)
	case err != nil && !errors.Is(err, ErrCacheHit):
		repo.logger.Warnw("Error processing task", "url", task.URL, "error", err)
	}

	repo.completeTask(task, note)
}

// RobotsNote ends a run whose start page robots.txt keeps the crawler from:
// the site refused it, which a lab should be told rather than see nothing.
const RobotsNote = "robots.txt disallows it"

// startNote is why a run ended without its start page, when the task was
// that page: a later page's trouble is not the run's.
func startNote(task *config.Task, why string) string {
	if task.CurrentDepth == 0 {
		return why
	}

	return ""
}

// taskState says whether a redelivered task was already completed, whether its
// run finished or lost its slot, and how often it was started. On a Redis
// error known is false and the task is processed anyway: every step after
// this is idempotent.
func (repo *CrawlerRepo) taskState(task *config.Task) (state runstates.TaskState, known bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	state, err := repo.runStateManager.TaskState(ctx, task.Run.ID, task.ID, repo.settings.RunState.SlotLease.Std())
	if err != nil {
		repo.logger.Warnw("Failed to read task state, processing anyway", "url", task.URL, "error", err)
		return runstates.TaskState{}, false
	}

	return state, true
}

func (repo *CrawlerRepo) processTask(task *config.Task, saverChan chan<- *data.PageData) error {
	if task.Run.UseCacheFlag {
		cached, errCached := repo.getCachedPage(task)

		if errCached == nil {
			if err := repo.sendChildren(task, cached.PageLinks); err != nil {
				return err
			}

			return ErrCacheHit
		}
	}

	pd, err := repo.processCrawlTask(task)
	if err != nil {
		return err
	}

	select {
	case saverChan <- pd:
		repo.logger.Debugw("Sent pageData to saverChan", "pd", pd)
	case <-time.After(repo.settings.Crawler.SaverSendTimeout.Std()):
		repo.logger.Warnw("Saver channel full, dropping page data", "url", task.URL)
	}

	errCache := repo.cachePages.Set(task.URL, pd, repo.settings.Cache.PageTTL.Std())
	if errCache != nil {
		repo.logger.Warnw("Failed to cache page", "url", task.URL, "depth", task.CurrentDepth, "err", errCache)
	}

	return repo.sendChildren(task, pd.PageLinks)
}

// sendChildren queues the page's links before the page itself is completed. The
// other order lets the run's count reach zero while its children are still
// uncounted, and the run is declared finished mid-crawl.
func (repo *CrawlerRepo) sendChildren(parent *config.Task, links []string) error {
	if parent.CurrentDepth+1 >= parent.Run.MaxDepth {
		return nil
	}

	var failed error

	for _, link := range links {
		if !parent.Run.InScope(link) || repo.Excluded(link) {
			continue
		}

		child := &config.Task{URL: link, CurrentDepth: parent.CurrentDepth + 1, Run: parent.Run}

		err := repo.cfg.TaskSender.SendTask(child)

		switch {
		case err == nil, errors.Is(err, processor.ErrRunLimitExceeded), errors.Is(err, processor.ErrInvalidURL):
		case errors.Is(err, processor.ErrRunNotActive):
			return nil
		default:
			failed = errors.Join(failed, err)
		}
	}

	if failed != nil {
		return fmt.Errorf("%w: %w", ErrChildrenNotSent, failed)
	}

	return nil
}

// completeTask counts the task down and acks it. Only the completion that takes the
// run to zero gets past the counted check - across all nodes - and it frees the
// slot directly. A failed count is not acked, so the task is redelivered; counting
// is idempotent, so the redelivery cannot count it twice.
// A note, when the run ends with this task, says why it read nothing.
func (repo *CrawlerRepo) completeTask(task *config.Task, note string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	left, counted, err := repo.runStateManager.CompleteTask(ctx, task.Run.ID, task.ID, repo.settings.RunState.SlotLease.Std())
	if err != nil {
		repo.logger.Errorw("Failed to complete task, leaving it for redelivery", "url", task.URL, "runID", task.Run.ID, "error", err)
		task.Nak(taskRetryDelay)

		return
	}

	task.Ack()

	if !counted || left > 0 {
		return
	}

	// On record before the slot is free and the state gone: that record is all
	// that keeps a redelivered copy of the run from being crawled again.
	repo.recordFinished(task.Run, note)

	ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := repo.runStateManager.ReleaseRunSlot(ctx, task.Run.ID); err != nil {
		repo.logger.Errorw("Failed to release run slot; it frees itself when the lease expires", "runID", task.Run.ID, "error", err)
	}

	if err := repo.runStateManager.CleanupRun(ctx, task.Run.ID); err != nil {
		repo.logger.Warnw("Failed to clean up run state", "runID", task.Run.ID, "error", err)
	}

	repo.logger.Infow("Run finished", "runID", task.Run.ID)
}

const (
	recordAttempts = 3
	recordTimeout  = 5 * time.Second
)

func (repo *CrawlerRepo) recordFinished(run *config.Run, note string) {
	if repo.runs == nil {
		return
	}

	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
		err := repo.runs.Finished(ctx, run, note)

		cancel()

		if err == nil {
			return
		}

		repo.logger.Warnw("Failed to record the end of the run", "runID", run.ID, "attempt", attempt, "error", err)

		if attempt == recordAttempts {
			return
		}

		time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
	}
}

func (repo *CrawlerRepo) processCrawlTask(task *config.Task) (*data.PageData, error) {
	canParse := repo.isAllowedByRobots(task.URL)
	if !canParse {
		repo.logger.Warnw("Skipping link because of robots.txt", "url", task.URL)
		return nil, ErrNotAllowedByRobots
	}

	pd, err := repo.scrap(task)
	if err != nil {
		repo.logger.Warnw("Failed to scrap page", "error", err)
		return nil, err
	}

	return pd, nil
}

func (repo *CrawlerRepo) scrap(task *config.Task) (*data.PageData, error) {
	repo.logger.Infow("scraping link", "url", task.URL)

	fetchRes, errFetch := repo.networker.Fetch(task.URL)
	if errFetch != nil {
		repo.logger.Warnw("Failed to fetch link", "url", task.URL, "depth", task.CurrentDepth, "err", errFetch)
		return nil, ErrFetching
	}

	pageURL, alias := pageIdentity(task.URL, fetchRes)
	if alias != "" && !repo.isAllowedByRobots(pageURL) {
		repo.logger.Warnw("Redirected to a page robots.txt disallows", "url", task.URL, "final", pageURL)
		return nil, ErrNotAllowedByRobots
	}

	if task.Run.ExtraFlags != nil {
		extra := repo.extraWorker.PerformExtraTask(task.URL, task.Run.ExtraFlags)

		if task.Run.ExtraFlags.ParseRenderedHTML {
			fetchRes.Body = extra.HTMLTask
		}
	}

	ctx := context.Background()

	var (
		parsed     *parser.ParseResult
		references []data.Reference
	)

	document := repo.readsDocument(task, fetchRes)

	if document {
		parsed, references = repo.readDocument(ctx, pageURL, fetchRes)
	} else {
		var errParse error

		parsed, errParse = repo.parser.Parse(ctx, &parser.ParseParams{
			Body:        fetchRes.Body,
			BaseURL:     linkBase(task.URL, fetchRes),
			ContentType: fetchRes.ContentType,
		})
		if errParse != nil {
			repo.logger.Warnw("Failed to parse page", "url", task.URL, "err", errParse)

			parsed = &parser.ParseResult{}
		}
	}

	if parsed.Title == "" {
		if clean := pageparser.CleanTitle(fetchRes.Filename, "", ""); clean != "" {
			parsed.Title = clean
		}
	}

	// After a temporary redirect elsewhere the body is another page's - a login
	// form, a mirror - and indexing it under pageURL would make pageURL findable by
	// text it does not have. That page is indexed when it is crawled itself. A
	// lab's document is the exception: whichever server handed it out, it is the
	// file the lab asked for, and its redirect target is never crawled on its own.
	if final, ok := urlnorm.Canonical(fetchRes.FinalURL, nil); !ok || final == pageURL || document {
		repo.submitDocument(ctx, pageURL, task.Run.ID, fetchRes, parsed)
	}

	pageData := &data.PageData{
		URL:           pageURL,
		Status:        fetchRes.Status,
		Title:         parsed.Title,
		Links:         parsed.AllURLs(),
		PageLinks:     parsed.URLsOfKind(parser.LinkPage),
		LastRunID:     task.Run.ID,
		LastUpdatedAt: time.Now(),
		FoundAt:       time.Now(),
		ContentType:   fetchRes.ContentType,
		References:    references,
		Published:     parsed.Published,
	}

	if fetchRes.Status == http.StatusNotFound || fetchRes.Status == http.StatusGone {
		pageData.References = []data.Reference{}
	}

	if alias != "" {
		pageData.Aliases = []string{alias}
		repo.removeDocument(ctx, alias, task.Run.ID)
	}

	return pageData, nil
}

// readsDocument: a lab added this very document, not a page that links to it.
// A document is whatever does not sniff as text - PDF, Office, EPUB, images.
func (repo *CrawlerRepo) readsDocument(task *config.Task, fetchRes *networker.FetchResult) bool {
	if repo.docs == nil || !task.Run.ReadDocuments || len(fetchRes.Body) == 0 ||
		strings.HasPrefix(http.DetectContentType(fetchRes.Body), "text/") {
		return false
	}

	start, ok1 := urlnorm.Canonical(task.Run.StartURL, nil)
	here, ok2 := urlnorm.Canonical(task.URL, nil)

	return ok1 && ok2 && start == here
}

// readDocument returns the document's text and no links: a document's links
// are its references, not pages of the lab. They are kept apart, for the lab
// to take or leave; nil when the document could not be read.
func (repo *CrawlerRepo) readDocument(ctx context.Context, url string, fetchRes *networker.FetchResult) (*parser.ParseResult, []data.Reference) {
	doc, err := repo.docs.Read(ctx, fetchRes.Body, fetchRes.ContentType)
	if err != nil {
		repo.logger.Warnw("Failed to read a document", "url", url, "type", fetchRes.ContentType, "err", err)
		return &parser.ParseResult{}, nil
	}

	references := repo.references(url, doc.References)

	repo.logger.Infow("Read a document", "url", url, "type", fetchRes.ContentType, "title", doc.Title,
		"runes", utf8.RuneCountInString(doc.Text), "references", len(references))

	return &parser.ParseResult{Title: doc.Title, Content: doc.Text, Published: doc.Published}, references
}

// A paper cites dozens of works, a thesis hundreds; past this many a list is
// not one anybody ticks through.
const maxReferences = 300

// references keeps what a lab could take as a source: web pages other than the
// document itself, not excluded from crawling, each once.
func (repo *CrawlerRepo) references(docURL string, found []data.Reference) []data.Reference {
	out := []data.Reference{}
	seen := map[string]bool{docURL: true}

	for _, ref := range found {
		u, ok := urlnorm.Canonical(ref.URL, nil)
		if !ok || seen[u] || repo.Excluded(u) {
			continue
		}

		seen[u] = true
		out = append(out, data.Reference{URL: u, Label: ref.Label})

		if len(out) == maxReferences {
			break
		}
	}

	return out
}

// pageIdentity names the page a fetch returned. When the requested URL turned out
// to be another name for a different one, the page is stored under that one and
// the requested URL comes back as its alias.
func pageIdentity(requested string, fetchRes *networker.FetchResult) (pageURL, alias string) {
	if canonical, ok := urlnorm.Canonical(requested, nil); ok {
		requested = canonical
	}

	identity, ok := urlnorm.Canonical(fetchRes.IdentityURL, nil)
	if !ok || identity == requested {
		return requested, ""
	}

	return identity, requested
}

// linkBase is where the document really came from, whatever it is stored under:
// relative links resolve against it.
// cutRunes keeps at most limit runes, ending at a paragraph break when one is
// near the end. It walks the string rather than converting it: the text it
// cuts may be megabytes.
func cutRunes(text string, limit int) string {
	if limit <= 0 {
		return text
	}

	n := 0

	for i := range text {
		if n == limit {
			kept := text[:i]
			if j := strings.LastIndex(kept, "\n\n"); j > len(kept)*3/4 {
				kept = kept[:j]
			}

			return kept
		}

		n++
	}

	return text
}

func linkBase(requested string, fetchRes *networker.FetchResult) string {
	if fetchRes.FinalURL == "" {
		return requested
	}

	return fetchRes.FinalURL
}

func (repo *CrawlerRepo) submitDocument(ctx context.Context, pageURL, runID string, fetchRes *networker.FetchResult, parsed *parser.ParseResult) {
	doc := &documents.Document{
		URL:         pageURL,
		Title:       parsed.Title,
		Content:     cutRunes(parsed.Content, repo.settings.Indexer.MaxRunes),
		ContentType: fetchRes.ContentType,
		RunID:       runID,
		FetchedAt:   time.Now(),
	}

	switch {
	case fetchRes.Status == http.StatusNotFound || fetchRes.Status == http.StatusGone:
		// The page is gone: an empty document removes whatever was indexed for it.
		doc.Title, doc.Content = "", ""
	case fetchRes.Status < 200 || fetchRes.Status >= 300:
		// Other errors are usually transient (5xx, 429, 403 from a rate limiter), and
		// an error body is not page content. Leave the indexed version alone.
		return
	case strings.TrimSpace(parsed.Content) == "":
		// Empty text on a live page more likely means extraction failed than that the
		// page is empty - and the legacy parser extracts no text at all. Treating it
		// as a removal would wipe the index.
		return
	}

	if err := repo.documents.Submit(ctx, doc); err != nil {
		repo.logger.Warnw("Failed to submit document", "url", pageURL, "err", err)
	}
}

// removeDocument drops whatever was indexed under a URL that is now only an alias.
func (repo *CrawlerRepo) removeDocument(ctx context.Context, pageURL, runID string) {
	doc := &documents.Document{URL: pageURL, RunID: runID, FetchedAt: time.Now()}

	if err := repo.documents.Submit(ctx, doc); err != nil {
		repo.logger.Warnw("Failed to remove alias from the index", "url", pageURL, "err", err)
	}
}

func (repo *CrawlerRepo) getCachedPage(task *config.Task) (*data.PageData, error) {
	cachedRaw, errCache := repo.cachePages.Get(task.URL)
	if errCache != nil {
		return nil, errCache
	}

	cached := new(data.PageData)
	if errUnmarshal := json.Unmarshal([]byte(cachedRaw), cached); errUnmarshal != nil {
		return nil, errUnmarshal
	}

	repo.logger.Infow("using cached page", "url", task.URL)

	return cached, nil
}

// Validate() already rejected patterns that do not compile.
func compileExclude(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		out = append(out, regexp.MustCompile(p))
	}

	return out
}

// Excluded matches the decoded URL: canonical URLs percent-encode every
// non-ASCII character, and the patterns are written in plain text.
func (repo *CrawlerRepo) Excluded(link string) bool {
	decoded, err := url.PathUnescape(link)
	if err != nil {
		decoded = link
	}

	for _, re := range repo.exclude {
		if re.MatchString(decoded) {
			return true
		}
	}

	return false
}

func (repo *CrawlerRepo) isAllowedByRobots(urlToCheck string) bool {
	return repo.robots.Allowed(urlToCheck)
}

// Shutdown expects the task input to be closed already: workers only exit when it
// is. The document sink is shut down after them, so no worker submits into a
// closed sink.
func (repo *CrawlerRepo) Shutdown(ctx context.Context) error {
	workersDone := make(chan struct{})
	go func() {
		repo.workers.Wait()
		close(workersDone)
	}()

	var errWait error

	select {
	case <-workersDone:
	case <-ctx.Done():
		errWait = fmt.Errorf("crawl workers still running at shutdown deadline: %w", ctx.Err())
	}

	go repo.networker.Stop()

	shutdowns := []func(context.Context) error{
		repo.extraWorker.Shutdown,
		repo.documents.Shutdown,
		repo.cachePages.Stop,
		repo.cacheRobots.Stop,
	}

	eg := &errgroup.Group{}
	for _, shutdown := range shutdowns {
		eg.Go(func() error {
			return shutdown(ctx)
		})
	}

	return errors.Join(errWait, eg.Wait())
}
