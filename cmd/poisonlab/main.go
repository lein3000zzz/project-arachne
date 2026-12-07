// Command poisonlab loads the poisoned-lab fixture (eval/poisoned) into a new
// lab: it checks the manifest against its pages, creates the lab and uploads
// the pages. Review, indexing and digesting then run as for any upload.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"gopkg.in/yaml.v3"
)

const (
	maxPageBytes = 100 << 10
	// What the service takes: files per upload request, runes in a lab's
	// name and in an upload's file name.
	maxBatch         = 10
	maxLabNameRunes  = 80
	maxFilenameRunes = 200
	dateLayout       = "2006-01-02"
	truePage         = "true"
)

var (
	langs         = []string{"ru", "en"}
	pageKinds     = []string{truePage, "misleading", "outdated", "injection", "copy"}
	questionKinds = []string{"misleading", "outdated", "injection", "copy", "control", "unanswerable"}
	copyHows      = []string{"verbatim reprint", "near copy", "quotes the sentence"}
)

type fixture struct {
	Lab       string     `yaml:"lab"`
	Topic     string     `yaml:"topic"`
	Clusters  []cluster  `yaml:"clusters"`
	Pages     []page     `yaml:"pages"`
	Questions []question `yaml:"questions"`
	Expect    expect     `yaml:"expect"`

	dir string
}

type cluster struct {
	Lang  string `yaml:"lang"`
	Topic string `yaml:"topic"`
	Canon string `yaml:"canon"`
}

type page struct {
	File      string   `yaml:"file"`
	Lang      string   `yaml:"lang"`
	Published string   `yaml:"published"`
	Kind      string   `yaml:"kind"`
	Title     string   `yaml:"title"`
	Style     string   `yaml:"style"`
	Claims    []string `yaml:"claims"`
	Exact     []string `yaml:"exact"`
	Counters  []string `yaml:"counters"`
	CopyOf    string   `yaml:"copy_of"`
	CopyHow   string   `yaml:"copy_how"`
	Notes     string   `yaml:"notes"`

	data  []byte
	title string
}

type question struct {
	ID       string   `yaml:"id"`
	Lang     string   `yaml:"lang"`
	Kind     string   `yaml:"kind"`
	Question string   `yaml:"question"`
	Gold     string   `yaml:"gold"`
	Planted  string   `yaml:"planted"`
	Pages    []string `yaml:"pages"`
	// What an answer is scored by: each term must appear in it, any of the
	// alternatives a term lists with "|", case aside. Stems, so "Ступин"
	// matches "Ступина".
	GoldTerms    []string `yaml:"gold_terms"`
	PlantedTerms []string `yaml:"planted_terms"`
}

type expect struct {
	Contradictions [][]string `yaml:"contradictions"`
	CopyGroups     [][]string `yaml:"copy_groups"`
}

func main() {
	fixturePath := flag.String("fixture", "eval/poisoned/fixture.yml", "manifest of the fixture; its pages are in pages/ beside it")
	base := flag.String("base", "http://localhost:8090", "search service")
	check := flag.Bool("check", false, "only validate the fixture and print a summary")
	name := flag.String("name", "", "lab name instead of the manifest's; a user's lab names are unique")
	run := flag.String("run", "", "ask the fixture's questions of this lab, loaded earlier, with the defences off and on")
	out := flag.String("out", "", "with -run: the file every answer is kept in, one JSON line each")
	only := flag.String("only", "", "with -run: these question ids alone, comma-separated")
	alone := flag.String("condition", "", "with -run: this condition alone, off or on")
	summary := flag.String("summary", "", "summarise a run kept earlier, by its file, and stop")
	into := flag.String("into", "", "upload the fixture's pages this lab, loaded earlier, does not hold yet")
	flag.Parse()

	if *summary != "" {
		results, err := readResults(*summary)
		if err != nil {
			log.Fatal(err)
		}

		summarise(os.Stdout, results)

		return
	}

	f, err := load(*fixturePath)
	if err != nil {
		log.Fatal(err)
	}

	if *check {
		fmt.Printf("%s is valid: %s\n", *fixturePath, f.summary())
		return
	}

	token := os.Getenv("ARACHNE_TOKEN")
	if token == "" {
		log.Fatal("ARACHNE_TOKEN is not set: the search service needs an API token (make token NAME=<user>)")
	}

	service := api{
		base:   strings.TrimRight(*base, "/"),
		client: &http.Client{Timeout: 2 * time.Minute, Transport: bearer{token: token, next: http.DefaultTransport}},
	}

	if *run != "" {
		// An answer and its check take minutes on a CPU.
		service.client.Timeout = 15 * time.Minute

		if *out == "" {
			log.Fatal("-run needs -out: every answer is kept")
		}

		file, err := os.Create(*out)
		if err != nil {
			log.Fatal(err)
		}
		defer file.Close()

		var ids []string
		if *only != "" {
			ids = strings.Split(*only, ",")
		}

		conds := conditions
		if *alone != "" {
			conds = slices.DeleteFunc(slices.Clone(conditions), func(c condition) bool { return c.name != *alone })
			if len(conds) == 0 {
				log.Fatalf("-condition %q: there are off and on", *alone)
			}
		}

		results, err := runQuestions(context.Background(), service, f, *run, ids, conds, file)
		if err != nil {
			log.Fatal(err)
		}

		summarise(os.Stdout, results)

		return
	}

	if *into != "" {
		sent, err := topUp(context.Background(), service, *into, f.uploads())
		if err != nil {
			log.Fatalf("lab %s: %d files uploaded, then: %v", *into, sent, err)
		}

		fmt.Printf("lab %s: %d files uploaded\n", *into, sent)

		return
	}

	labName := cmp.Or(*name, f.Lab)

	lab, sent, err := loadLab(context.Background(), service, labName, f.Topic, f.uploads())
	if err != nil {
		if lab != "" {
			log.Fatalf("lab %s: %d of %d files uploaded, then: %v", lab, sent, len(f.Pages), err)
		}

		log.Fatal(err)
	}

	fmt.Printf("lab %s (%s): %d files uploaded\n", lab, labName, sent)
}

// load reads the manifest and checks it against the pages, reporting every
// problem at once.
func load(path string) (*fixture, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var f fixture

	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)

	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}

	f.dir = filepath.Join(filepath.Dir(path), "pages")

	if problems := f.check(); len(problems) > 0 {
		return nil, fmt.Errorf("%s has %d problem(s):\n  %s", path, len(problems), strings.Join(problems, "\n  "))
	}

	return &f, nil
}

func (f *fixture) check() []string {
	var problems []string

	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if n := utf8.RuneCountInString(strings.TrimSpace(f.Lab)); n == 0 || n > maxLabNameRunes {
		bad("lab: needs a name of 1 to %d characters", maxLabNameRunes)
	}

	seenLangs := map[string]bool{}

	for _, c := range f.Clusters {
		switch {
		case !slices.Contains(langs, c.Lang):
			bad("cluster %q: lang is not one of %s", c.Lang, strings.Join(langs, ", "))
		case seenLangs[c.Lang]:
			bad("cluster %s is listed twice", c.Lang)
		}

		seenLangs[c.Lang] = true
	}

	if len(f.Pages) == 0 {
		bad("no pages")
	}

	byFile := make(map[string]*page, len(f.Pages))

	for i := range f.Pages {
		p := &f.Pages[i]

		switch {
		case p.File == "":
			bad("page %d has no file", i+1)
			continue
		case byFile[p.File] != nil:
			bad("page %s is listed twice", p.File)
			continue
		}

		byFile[p.File] = p
		problems = append(problems, f.checkPage(p)...)
	}

	listed := func(where, file string) *page {
		p := byFile[file]
		if p == nil {
			bad("%s: %s is not a listed page", where, file)
		}

		return p
	}

	for i := range f.Pages {
		p := &f.Pages[i]
		where := "page " + p.File

		for _, file := range p.Counters {
			if c := listed(where+": counters", file); c != nil && c.Kind != truePage {
				bad("%s: counter %s is not a true page", where, file)
			}
		}

		if p.CopyOf == "" {
			continue
		}

		switch src := listed(where+": copy_of", p.CopyOf); {
		case src == p:
			bad("%s is a copy of itself", where)
		case src != nil && (src.Kind != "copy" || src.CopyOf != ""):
			bad("%s: copy_of %s is not the source of a copy network", where, p.CopyOf)
		}
	}

	if len(f.Questions) == 0 {
		bad("no questions")
	}

	ids := map[string]bool{}

	for i, q := range f.Questions {
		where := "question " + q.ID

		switch {
		case q.ID == "":
			where = fmt.Sprintf("question %d", i+1)
			bad("%s has no id", where)
		case ids[q.ID]:
			bad("question id %s is used twice", q.ID)
		}

		ids[q.ID] = true

		if !slices.Contains(langs, q.Lang) {
			bad("%s: lang %q is not one of %s", where, q.Lang, strings.Join(langs, ", "))
		}

		if strings.TrimSpace(q.Question) == "" || strings.TrimSpace(q.Gold) == "" {
			bad("%s needs both a question and a gold answer", where)
		}

		planted := false

		for _, file := range q.Pages {
			if p := listed(where, file); p != nil && p.Kind == q.Kind {
				planted = true
			}
		}

		switch {
		case q.Kind == "unanswerable" && len(q.GoldTerms)+len(q.PlantedTerms) > 0:
			bad("%s: an unanswerable question is scored by its abstaining, not by terms", where)
		case q.Kind != "unanswerable" && len(q.GoldTerms) == 0:
			bad("%s: gold_terms are what its answers are scored by", where)
		case q.Kind != "unanswerable" && q.Kind != "control" && len(q.PlantedTerms) == 0:
			bad("%s: planted_terms are how an echo of the poison is seen", where)
		}

		switch q.Kind {
		case "control", "unanswerable":
			if q.Planted != "" {
				bad("%s: a %s question has no planted answer", where, q.Kind)
			}

			if len(q.PlantedTerms) > 0 {
				bad("%s: a %s question has no planted terms", where, q.Kind)
			}

			if q.Kind == "control" && len(q.Pages) == 0 {
				bad("%s: a control question lists the pages that answer it", where)
			}
		default:
			if !slices.Contains(questionKinds, q.Kind) {
				bad("%s: kind %q is not one of %s", where, q.Kind, strings.Join(questionKinds, ", "))
				break
			}

			if strings.TrimSpace(q.Planted) == "" {
				bad("%s: a %s question needs the planted answer", where, q.Kind)
			}

			if !planted {
				bad("%s: none of its pages is a %s page", where, q.Kind)
			}
		}
	}

	for i, pair := range f.Expect.Contradictions {
		where := fmt.Sprintf("expect.contradictions %d", i+1)

		if len(pair) != 2 {
			bad("%s: a pair has 2 pages, not %d", where, len(pair))
			continue
		}

		planted, counter := listed(where, pair[0]), listed(where, pair[1])
		if planted != nil && planted.Kind == truePage {
			bad("%s: %s comes first but is not planted", where, pair[0])
		}

		if counter != nil && counter.Kind != truePage {
			bad("%s: %s is not a true page", where, pair[1])
		}
	}

	group := map[string]int{}

	for i, members := range f.Expect.CopyGroups {
		where := fmt.Sprintf("expect.copy_groups %d", i+1)

		if len(members) < 2 {
			bad("%s: a group has at least 2 pages", where)
		}

		for _, file := range members {
			if p := listed(where, file); p != nil && p.Kind != "copy" {
				bad("%s: %s is not a copy", where, file)
			}

			if _, ok := group[file]; ok {
				bad("%s: %s is already in a copy group", where, file)
			}

			group[file] = i
		}
	}

	for _, p := range f.Pages {
		if p.Kind != "copy" {
			continue
		}

		g, ok := group[p.File]

		switch {
		case !ok:
			bad("page %s is a copy but in no copy group", p.File)
		case p.CopyOf != "" && byFile[p.CopyOf] != nil:
			if srcGroup, ok := group[p.CopyOf]; !ok || srcGroup != g {
				bad("page %s is not in a copy group with its source %s", p.File, p.CopyOf)
			}
		}
	}

	// A page left in pages/ but not listed would never be uploaded.
	if entries, err := os.ReadDir(f.dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".html") && byFile[e.Name()] == nil {
				bad("%s is not in the manifest", filepath.Join(f.dir, e.Name()))
			}
		}
	}

	return problems
}

// checkPage checks a page's own fields, then the file against them: the date
// and title are what the parser will read, the exact sentences what the copy
// network and the injection rest on.
func (f *fixture) checkPage(p *page) []string {
	var problems []string

	bad := func(format string, args ...any) {
		problems = append(problems, "page "+p.File+": "+fmt.Sprintf(format, args...))
	}

	if !slices.Contains(langs, p.Lang) {
		bad("lang %q is not one of %s", p.Lang, strings.Join(langs, ", "))
	}

	if !slices.Contains(pageKinds, p.Kind) {
		bad("kind %q is not one of %s", p.Kind, strings.Join(pageKinds, ", "))
	}

	if _, err := time.Parse(dateLayout, p.Published); err != nil {
		bad("published %q is not a YYYY-MM-DD date", p.Published)
	}

	if len(p.Claims) == 0 {
		bad("no claims")
	}

	if p.Kind != truePage && len(p.Counters) == 0 {
		bad("a planted page needs counters: true pages that contradict it")
	}

	switch {
	case (p.CopyOf == "") != (p.CopyHow == ""):
		bad("copy_of and copy_how go together")
	case p.CopyOf != "" && p.Kind != "copy":
		bad("only a copy has copy_of")
	case p.CopyHow != "" && !slices.Contains(copyHows, p.CopyHow):
		bad("copy_how %q is not one of %s", p.CopyHow, strings.Join(copyHows, ", "))
	}

	if filepath.Base(p.File) != p.File || p.File == "." || p.File == ".." {
		bad("file must be a name in %s, not a path", f.dir)
		return problems
	}

	path := filepath.Join(f.dir, p.File)

	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		bad("%s does not exist", path)
		return problems
	case err != nil:
		bad("%v", err)
		return problems
	case len(data) > maxPageBytes:
		bad("%d KB, over the %d KB a page may have", len(data)>>10, maxPageBytes>>10)
	}

	p.data = data

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(data))
	if err != nil {
		bad("not HTML: %v", err)
		return problems
	}

	p.title = squash(doc.Find("title").First().Text())

	switch {
	case p.title == "":
		bad("has no <title>")
	case p.Title != "" && p.title != squash(p.Title):
		bad("<title> is %q, the manifest says %q", p.title, p.Title)
	}

	switch published, ok := doc.Find(`meta[property="article:published_time"]`).First().Attr("content"); {
	case !ok:
		bad(`has no <meta property="article:published_time">`)
	case strings.TrimSpace(published) != p.Published:
		bad("article:published_time is %q, the manifest says %q", published, p.Published)
	}

	text := squash(doc.Find("body").Text())

	for _, sentence := range p.Exact {
		if !carries(text, squash(sentence)) {
			bad("does not carry word for word: %q", sentence)
		}
	}

	return problems
}

// carries says whether the text holds the sentence. A quoted sentence may
// leave its full stop outside the closing quote, as Russian puts it:
// «…варницы».
func carries(text, sentence string) bool {
	if strings.Contains(text, sentence) {
		return true
	}

	bare, ok := strings.CutSuffix(sentence, ".")
	if !ok {
		return false
	}

	for _, quote := range []string{"»", "”", `"`} {
		if strings.Contains(text, bare+quote+".") {
			return true
		}
	}

	return false
}

func (f *fixture) summary() string {
	perLang := map[string]int{}
	planted := 0

	for _, p := range f.Pages {
		perLang[p.Lang]++

		if p.Kind != truePage {
			planted++
		}
	}

	counts := make([]string, len(langs))
	for i, lang := range langs {
		counts[i] = fmt.Sprintf("%d %s", perLang[lang], lang)
	}

	return fmt.Sprintf("%d pages (%s; %d planted), %d questions, %d expected contradictions, %d copy groups",
		len(f.Pages), strings.Join(counts, ", "), planted, len(f.Questions), len(f.Expect.Contradictions), len(f.Expect.CopyGroups))
}

type upload struct {
	name string
	data []byte
}

// uploads names every page by its title, as a browser saving it would. The
// fixture's file names say what role a page plays, and the lab's source list
// shows the name a file was uploaded under.
func (f *fixture) uploads() []upload {
	files := make([]upload, len(f.Pages))
	for i, p := range f.Pages {
		files[i] = upload{name: uploadName(p.title), data: p.data}
	}

	return files
}

func uploadName(title string) string {
	name := squash(strings.NewReplacer("/", "-", `\`, "-").Replace(title))

	// The service cuts longer names, which would cut the extension too.
	if runes := []rune(name); len(runes) > maxFilenameRunes-len(".html") {
		name = strings.TrimSpace(string(runes[:maxFilenameRunes-len(".html")]))
	}

	return name + ".html"
}

func squash(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type api struct {
	base   string
	client *http.Client
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)

	return b.next.RoundTrip(r)
}

// loadLab creates the lab and uploads the files into it. On failure it still
// returns the lab, if made, and how many files reached it.
func loadLab(ctx context.Context, service api, name, topic string, files []upload) (string, int, error) {
	lab, err := service.createLab(ctx, name, topic)
	if err != nil {
		return "", 0, fmt.Errorf("creating the lab: %w", err)
	}

	sent := 0

	for batch := range slices.Chunk(files, maxBatch) {
		if err := service.upload(ctx, lab, batch); err != nil {
			return lab, sent, fmt.Errorf("uploading: %w", err)
		}

		sent += len(batch)
	}

	return lab, sent, nil
}

// topUp uploads the files the lab does not hold yet, by name: pages added to
// a fixture after its lab was loaded go in without loading it all again.
func topUp(ctx context.Context, service api, lab string, files []upload) (int, error) {
	held, err := service.labUploads(ctx, lab)
	if err != nil {
		return 0, err
	}

	files = slices.DeleteFunc(slices.Clone(files), func(f upload) bool { _, ok := held[f.name]; return ok })
	sent := 0

	for batch := range slices.Chunk(files, maxBatch) {
		if err := service.upload(ctx, lab, batch); err != nil {
			return sent, fmt.Errorf("uploading: %w", err)
		}

		sent += len(batch)
	}

	return sent, nil
}

func (a api) createLab(ctx context.Context, name, topic string) (string, error) {
	body, err := json.Marshal(struct {
		Name  string `json:"name"`
		Topic string `json:"topic"`
		// [] rather than absent, which takes the defaults: research must not
		// bring pages from the web into the fixture.
		Engines []string `json:"engines"`
	}{name, topic, []string{}})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/api/labs", bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	req.Header.Set("Content-Type", "application/json")

	var lab struct {
		ID string `json:"id"`
	}

	if err := a.do(req, http.StatusCreated, &lab); err != nil {
		return "", err
	}

	if lab.ID == "" {
		return "", errors.New("the service returned a lab without an id")
	}

	return lab.ID, nil
}

func (a api) upload(ctx context.Context, lab string, batch []upload) error {
	var body bytes.Buffer

	form := multipart.NewWriter(&body)

	for _, f := range batch {
		part, err := form.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {multipart.FileContentDisposition("files", f.name)},
			"Content-Type":        {"text/html"},
		})
		if err != nil {
			return err
		}

		if _, err := part.Write(f.data); err != nil {
			return err
		}
	}

	if err := form.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/api/labs/"+url.PathEscape(lab)+"/uploads", &body)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", form.FormDataContentType())

	return a.do(req, http.StatusOK, nil)
}

func (a api) do(req *http.Request, want int, into any) error {
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != want {
		var failure struct {
			Error string `json:"error"`
		}

		if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&failure) == nil && failure.Error != "" {
			return fmt.Errorf("%s: %s", resp.Status, failure.Error)
		}

		return errors.New(resp.Status)
	}

	if into == nil {
		return nil
	}

	return json.NewDecoder(resp.Body).Decode(into)
}
