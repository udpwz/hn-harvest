package main

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime/multipart"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

//go:embed picks.html
var picksTemplate string

var (
	steps     = []string{"videos", "books", "picks"}
	pickKinds = []string{"papers", "podcasts", "github"}
)

type indexer struct {
	runs, picksJSON, picksOut string
	env                       map[string]string
}

func newIndexer() *indexer {
	data := cmp.Or(os.Getenv("HARVEST_DATA"), "/data")
	return &indexer{
		runs:      filepath.Join(data, "runs"),
		picksJSON: filepath.Join(data, "picks.json"),
		picksOut:  cmp.Or(os.Getenv("HARVEST_PICKS_OUT"), "/picks"),
		env:       loadEnv(cmp.Or(os.Getenv("HARVEST_ENV_FILE"), "/run/hn-harvest.env")),
	}
}

func loadEnv(path string) map[string]string {
	env := map[string]string{}
	if b, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && !strings.HasPrefix(k, "#") {
				env[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
	}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return env
}

func (ix *indexer) cfg(k string) (string, error) {
	if v := strings.TrimRight(ix.env[k], "/"); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s is not set", k)
}

type report struct {
	Done     []string       `json:"done"`
	Videos   any            `json:"videos,omitempty"`
	Books    any            `json:"books,omitempty"`
	Picks    map[string]int `json:"picks,omitempty"`
	Errors   []stepError    `json:"errors,omitempty"`
	Finished string         `json:"finished,omitempty"`
}

type stepError struct {
	Step  string `json:"step"`
	At    string `json:"at"`
	Error string `json:"error"`
}

func (ix *indexer) runIDs() []string {
	entries, _ := os.ReadDir(ix.runs)
	var ids []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
	}
	slices.Sort(ids)
	return ids
}

func (ix *indexer) loadReport(runID string) (report, error) {
	var r report
	err := readJSON(filepath.Join(ix.runs, runID, "index_report.json"), &r)
	return r, err
}

func pending(r report) []string {
	var out []string
	for _, s := range steps {
		if !slices.Contains(r.Done, s) {
			out = append(out, s)
		}
	}
	return out
}

func (ix *indexer) sync() error {
	if repo := ix.env["HARVEST_REPO"]; repo != "" {
		if err := ix.fetchReleases(repo); err != nil {
			logf("fetching releases failed: %v", err)
		}
	}
	var failed []string
	for _, id := range ix.runIDs() {
		r, err := ix.loadReport(id)
		if err != nil {
			return err
		}
		if len(pending(r)) > 0 && !ix.indexRun(id, r) {
			failed = append(failed, id)
		}
	}
	if _, err := os.Stat(filepath.Join(ix.picksOut, "index.html")); errors.Is(err, os.ErrNotExist) {
		if err := ix.render(); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("runs left incomplete (retried next sync): %v", failed)
	}
	return nil
}

func (ix *indexer) status() error {
	ids := ix.runIDs()
	for _, id := range ids[max(0, len(ids)-12):] {
		var m manifest
		if err := readJSON(filepath.Join(ix.runs, id, "manifest.json"), &m); err != nil {
			return err
		}
		r, err := ix.loadReport(id)
		if err != nil {
			return err
		}
		p := "none"
		if left := pending(r); len(left) > 0 {
			p = strings.Join(left, ",")
		}
		fmt.Printf("%s counts=%v pending=%s\n", id, m.Counts, p)
	}
	return nil
}

func (ix *indexer) indexRun(runID string, r report) bool {
	dir := filepath.Join(ix.runs, runID)
	for _, step := range pending(r) {
		var err error
		switch step {
		case "videos":
			err = ix.indexVideos(dir, &r)
		case "books":
			err = ix.indexBooks(dir, &r)
		case "picks":
			err = ix.indexPicks(dir, &r)
		}
		if err != nil {
			r.Errors = append(r.Errors, stepError{step, nowISO(), truncate(err.Error(), 500)})
			logf("%s %s FAILED: %v", runID, step, err)
			continue
		}
		r.Done = append(r.Done, step)
	}
	r.Finished = nowISO()
	if err := writeJSON(filepath.Join(dir, "index_report.json"), r); err != nil {
		logf("%s: writing report: %v", runID, err)
	}
	if len(pending(r)) > 0 {
		logf("%s: incomplete, will retry", runID)
		return false
	}
	logf("%s: indexed", runID)
	return true
}

func (ix *indexer) fetchReleases(repo string) error {
	var releases []struct {
		Tag    string `json:"tag_name"`
		Draft  bool   `json:"draft"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := httpJSON("GET", "https://api.github.com/repos/"+repo+"/releases?per_page=30", nil, githubHeaders(), &releases); err != nil {
		return err
	}
	if err := os.MkdirAll(ix.runs, 0o755); err != nil {
		return err
	}
	for _, rel := range releases {
		runID, ok := strings.CutPrefix(rel.Tag, "run-")
		if !ok || rel.Draft {
			continue
		}
		if _, err := os.Stat(filepath.Join(ix.runs, runID)); err == nil {
			continue
		}
		tmp := filepath.Join(ix.runs, "."+runID+".tmp")
		os.RemoveAll(tmp)
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			return err
		}
		for _, a := range rel.Assets {
			if err := download(a.URL, filepath.Join(tmp, filepath.Base(a.Name))); err != nil {
				return err
			}
		}
		if err := os.Rename(tmp, filepath.Join(ix.runs, runID)); err != nil {
			return err
		}
		logf("fetched release %s (%d files)", rel.Tag, len(rel.Assets))
	}
	return nil
}

func (ix *indexer) indexVideos(dir string, r *report) error {
	videos, err := readJSONL(filepath.Join(dir, "videos.jsonl"))
	if err != nil || len(videos) == 0 {
		return err
	}
	slices.SortStableFunc(videos, func(a, b item) int { return cmp.Compare(num(b, "score"), num(a, "score")) })
	byArea := map[string][]string{}
	for _, v := range videos {
		cats, _ := v["categories"].([]any)
		var areas []string
		for _, c := range cats {
			if a := str(asItem(c), "area_name"); a != "" {
				areas = addUnique(areas, a)
			}
		}
		if len(areas) == 0 {
			areas = []string{cmp.Or(ix.env["VIDEOS_DEFAULT_PLAYLIST"], "HN Recent")}
		}
		for _, a := range areas {
			byArea[a] = append(byArea[a], str(v, "_id"))
		}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	ts := nowISO()
	for _, area := range slices.Sorted(maps.Keys(byArea)) {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, area+"-videos.csv"))
		h.Set("Content-Type", "text/csv")
		part, err := mw.CreatePart(h)
		if err != nil {
			return err
		}
		w := csv.NewWriter(part)
		w.Write([]string{"Video Id", "Playlist Video Creation Timestamp"})
		for _, vid := range byArea[area] {
			w.Write([]string{vid, ts})
		}
		if w.Flush(); w.Error() != nil {
			return w.Error()
		}
	}
	if err := mw.Close(); err != nil {
		return err
	}

	base, err := ix.cfg("VIDEOS_URL")
	if err != nil {
		return err
	}
	var session struct {
		SessionID string `json:"sessionId"`
	}
	if err := httpJSON("POST", base+"/api/import/analyze", body.Bytes(),
		map[string]string{"Content-Type": mw.FormDataContentType()}, &session); err != nil {
		return err
	}
	var res struct {
		PlaylistsCreated int `json:"playlistsCreated"`
		VideosAdded      int `json:"playlistVideosAdded"`
	}
	if err := httpJSON("POST", base+"/api/import/commit", map[string]any{
		"sessionId": session.SessionID,
		"playlists": map[string]any{"enabled": true, "excludedNames": []string{}},
		"channels":  map[string]any{"enabled": false},
		"history":   map[string]any{"enabled": false},
	}, nil, &res); err != nil {
		return err
	}
	counts := map[string]int{}
	for a, v := range byArea {
		counts[a] = len(v)
	}
	r.Videos = map[string]any{"areas": counts, "memberships_added": res.VideosAdded, "playlists_created": res.PlaylistsCreated}
	logf("videos: %d -> %d playlists, %d added", len(videos), len(byArea), res.VideosAdded)
	return nil
}

func asItem(v any) item {
	m, _ := v.(map[string]any)
	return m
}

func sourceName(it item) string {
	if str(it, "_source") == "hn" {
		return "Hacker News"
	}
	return "HackerTube"
}

func (ix *indexer) indexBooks(dir string, r *report) error {
	books, err := readJSONL(filepath.Join(dir, "books.jsonl"))
	if err != nil || len(books) == 0 {
		return err
	}
	key, err := ix.cfg("BOOKS_API_KEY")
	if err != nil {
		return err
	}
	base, err := ix.cfg("BOOKS_URL")
	if err != nil {
		return err
	}
	base += "/api/v1/book-requests"
	hdr := map[string]string{"X-API-Key": key}
	slices.SortStableFunc(books, func(a, b item) int { return cmp.Compare(num(b, "users"), num(a, "users")) })

	type failure struct{ ID, Title, Error string }
	res := struct {
		Requested        int       `json:"requested"`
		AlreadyRequested int       `json:"already_requested"`
		Owned            int       `json:"owned"`
		Failed           []failure `json:"failed"`
	}{Failed: []failure{}}
	for i := 0; i < len(books); i += 25 {
		chunk := books[i:min(i+25, len(books))]
		query := make([]map[string]string, len(chunk))
		authors := make([][]string, len(chunk))
		for j, b := range chunk {
			authors[j] = strs(b, "authors")
			first := ""
			if len(authors[j]) > 0 {
				first = authors[j][0]
			}
			query[j] = map[string]string{"title": truncate(str(b, "title"), 500), "author": first, "mediaKind": "ebook"}
		}
		var avail []struct {
			OwnedBookID       *int `json:"ownedBookId"`
			ExistingRequestID *int `json:"existingRequestId"`
		}
		if err := httpJSON("POST", base+"/availability", map[string]any{"items": query}, hdr, &avail); err != nil {
			return err
		}
		for j, b := range chunk {
			switch {
			case j < len(avail) && avail[j].OwnedBookID != nil:
				res.Owned++
			case j < len(avail) && avail[j].ExistingRequestID != nil:
				res.AlreadyRequested++
			default:
				names := authors[j][:min(len(authors[j]), 20)]
				for k := range names {
					names[k] = truncate(names[k], 255)
				}
				note := fmt.Sprintf("%s · %d HN recommenders · %s", sourceName(b), int(num(b, "users")), str(b, "url"))
				err := httpJSON("POST", base, map[string]any{
					"mediaKind": "ebook", "title": truncate(str(b, "title"), 500),
					"authors": names, "note": truncate(note, 1000),
				}, hdr, nil)
				if err != nil {
					res.Failed = append(res.Failed, failure{str(b, "_id"), str(b, "title"), truncate(err.Error(), 300)})
				} else {
					res.Requested++
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
	}
	r.Books = res
	logf("books: %d requested, %d already requested, %d owned, %d failed",
		res.Requested, res.AlreadyRequested, res.Owned, len(res.Failed))
	if len(res.Failed) > 0 {
		return fmt.Errorf("%d book requests failed", len(res.Failed))
	}
	return nil
}

type picksFile struct {
	Items   map[string]item `json:"items"`
	Updated string          `json:"updated,omitempty"`
}

var pickFields = []string{"_kind", "_id", "_run", "_source", "title", "authors", "url", "description", "area", "category", "users", "months"}

func (ix *indexer) loadPicks() (picksFile, error) {
	var p picksFile
	if err := readJSON(ix.picksJSON, &p); err != nil {
		return p, err
	}
	items := map[string]item{}
	for _, it := range p.Items {
		items[pickKey(it)] = it
	}
	p.Items = items
	return p, nil
}

func pickKey(it item) string {
	u := strings.TrimSuffix(strings.ToLower(str(it, "url")), "/")
	if u == "" {
		u = str(it, "_id")
	}
	return str(it, "_kind") + ":" + u
}

func (ix *indexer) indexPicks(dir string, r *report) error {
	p, err := ix.loadPicks()
	if err != nil {
		return err
	}
	r.Picks = map[string]int{}
	for _, kind := range pickKinds {
		items, err := readJSONL(filepath.Join(dir, kind+".jsonl"))
		if err != nil {
			return err
		}
		for _, it := range items {
			slim := item{}
			for _, f := range pickFields {
				slim[f] = it[f]
			}
			p.Items[pickKey(slim)] = slim
		}
		r.Picks[kind] = len(items)
	}
	p.Updated = nowISO()
	if err := writeJSON(ix.picksJSON, p); err != nil {
		return err
	}
	logf("picks: %v added, %d on the page", r.Picks, len(p.Items))
	return ix.renderPicks(p)
}

func (ix *indexer) render() error {
	p, err := ix.loadPicks()
	if err != nil {
		return err
	}
	return ix.renderPicks(p)
}

func (ix *indexer) renderPicks(p picksFile) error {
	var items []item
	latest := ""
	for _, k := range slices.Sorted(maps.Keys(p.Items)) {
		items = append(items, p.Items[k])
		latest = max(latest, str(p.Items[k], "_run"))
	}
	var m manifest
	m.InitialFeed = true
	if latest != "" {
		if err := readJSON(filepath.Join(ix.runs, latest, "manifest.json"), &m); err != nil {
			return err
		}
	}
	data, err := json.Marshal(map[string]any{"items": items, "updated": cmp.Or(p.Updated, nowISO()), "latest": latest, "initial": m.InitialFeed})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(ix.picksOut, 0o755); err != nil {
		return err
	}
	page := strings.Replace(picksTemplate, "__DATA__", string(data), 1)
	return atomicWrite(filepath.Join(ix.picksOut, "index.html"), []byte(page))
}
