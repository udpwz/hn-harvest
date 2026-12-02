package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const source = "https://hacker-tube.org/data"

var kinds = []string{"videos", "books", "papers", "podcasts", "github"}

func sourceURL(kind string) string {
	if kind == "videos" {
		return source + "/videos.json"
	}
	return source + "/collections/" + kind + ".json"
}

type sourceMeta struct {
	ETag  string `json:"etag,omitempty"`
	Asof  any    `json:"asof"`
	Total int    `json:"total"`
}

type runEntry struct {
	RunID string `json:"run_id"`
	New   int    `json:"new"`
}

type state struct {
	Seen        map[string]map[string]string `json:"seen"`
	LastID      map[string]string            `json:"last_id"`
	Source      map[string]*sourceMeta       `json:"source"`
	LastChecked string                       `json:"last_checked,omitempty"`
	Runs        []runEntry                   `json:"runs"`
	HN          *hnState                     `json:"hn"`
}

type manifest struct {
	RunID       string         `json:"run_id"`
	Created     string         `json:"created"`
	InitialFeed bool           `json:"initial_feed"`
	Counts      map[string]int `json:"counts"`
}

func loadState(path string) (state, error) {
	st := state{Seen: map[string]map[string]string{}, LastID: map[string]string{}, Source: map[string]*sourceMeta{}}
	if err := readJSON(path, &st); err != nil {
		return st, err
	}
	for _, kind := range kinds {
		if st.Seen[kind] == nil {
			st.Seen[kind] = map[string]string{}
		}
		if st.Source[kind] == nil {
			st.Source[kind] = &sourceMeta{}
		}
	}
	if st.HN == nil {
		st.HN = &hnState{}
	}
	if st.HN.Mentions == nil {
		st.HN.Mentions = map[string]*mention{}
	}
	return st, nil
}

func (st *state) isSeen(kind, id string) bool {
	_, ok := st.Seen[kind][id]
	return ok
}

func (st *state) markNew(kind, id, runID string) bool {
	if id == "" || st.isSeen(kind, id) {
		return false
	}
	st.Seen[kind][id] = runID
	st.LastID[kind] = id
	return true
}

func itemID(kind string, it item) string {
	switch kind {
	case "videos":
		return str(it, "vid")
	case "github":
		if m := reGitHub.FindStringSubmatch(str(it, "url")); m != nil {
			if id := repoKey(m[1], m[2]); id != "" {
				return id
			}
		}
	}
	return str(it, "id")
}

func keepHackerTube(kind string, it item) bool {
	if kind != "videos" {
		return true
	}
	hn, _ := it["hn"].(map[string]any)
	return str(it, "shelf_life") != "news" && num(hn, "recommenders") > 0
}

func fetchHackerTube(kind string, meta *sourceMeta) ([]item, error) {
	hdr := map[string]string{}
	if meta.ETag != "" {
		hdr["If-None-Match"] = meta.ETag
	}
	resp, err := do("GET", sourceURL(kind), nil, hdr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil, nil
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var items []item
	if kind == "videos" {
		err = dec.Decode(&items)
		meta.Asof = nil
	} else {
		var coll struct {
			Asof  any    `json:"asof"`
			Items []item `json:"items"`
		}
		err = dec.Decode(&coll)
		items, meta.Asof = coll.Items, coll.Asof
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sourceURL(kind), err)
	}
	meta.ETag, meta.Total = resp.Header.Get("ETag"), len(items)
	return items, nil
}

func scrape(args []string) error {
	fl := flag.NewFlagSet("scrape", flag.ExitOnError)
	statePath := fl.String("state", "state/state.json", "state file")
	outDir := fl.String("out", "out", "output directory")
	fl.Parse(args)

	st, err := loadState(*statePath)
	if err != nil {
		return err
	}
	stamp := time.Now().UTC().Truncate(time.Second)
	runID := stamp.Format("2006-01-02")
	initial := len(st.Runs) == 0

	fresh := map[string][]item{}
	for _, kind := range kinds {
		items, err := fetchHackerTube(kind, st.Source[kind])
		if err != nil {
			return err
		}
		if items == nil {
			fmt.Printf("hackertube %s: unchanged\n", kind)
			continue
		}
		before := len(fresh[kind])
		for _, it := range items {
			if keepHackerTube(kind, it) && st.markNew(kind, itemID(kind, it), runID) {
				it["_source"] = "hackertube"
				fresh[kind] = append(fresh[kind], it)
			}
		}
		fmt.Printf("hackertube %s: %d in source, %d new\n", kind, len(items), len(fresh[kind])-before)
	}

	promoted, err := mineHN(&st, stamp, runID)
	if err != nil {
		return fmt.Errorf("hn mining: %w", err)
	}
	for kind, items := range promoted {
		fmt.Printf("hn %s: %d promoted\n", kind, len(items))
		fresh[kind] = append(fresh[kind], items...)
	}

	runDir := filepath.Join(*outDir, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	counts, total := map[string]int{}, 0
	for _, kind := range kinds {
		counts[kind] = len(fresh[kind])
		total += counts[kind]
		if counts[kind] == 0 {
			continue
		}
		if err := writeRun(filepath.Join(runDir, kind+".jsonl"), kind, runID, fresh[kind]); err != nil {
			return err
		}
	}
	m := manifest{RunID: runID, Created: stamp.Format(time.RFC3339), InitialFeed: initial, Counts: counts}
	if err := writeJSON(filepath.Join(runDir, "manifest.json"), m); err != nil {
		return err
	}

	st.LastChecked = m.Created
	st.Runs = append(st.Runs, runEntry{RunID: runID, New: total})
	if err := os.MkdirAll(filepath.Dir(*statePath), 0o755); err != nil {
		return err
	}
	if err := writeJSON(*statePath, st); err != nil {
		return err
	}

	parts := make([]string, len(kinds))
	for i, k := range kinds {
		parts[i] = fmt.Sprintf("%s %d", k, counts[k])
	}
	notes := "New items: " + strings.Join(parts, ", ")
	fmt.Printf("run %s: %d new items. %s\n", runID, total, notes)
	if out := os.Getenv("GITHUB_OUTPUT"); out != "" {
		f, err := os.OpenFile(out, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintf(f, "run_id=%s\nnew=%d\nnotes=%s\n", runID, total, notes)
	}
	return nil
}

func writeRun(path, kind, runID string, items []item) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, it := range items {
		it["_kind"], it["_id"], it["_run"] = kind, itemID(kind, it), runID
		if err := enc.Encode(it); err != nil {
			return err
		}
	}
	return w.Flush()
}
