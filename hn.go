package main

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	algolia   = "https://hn.algolia.com/api/v1/search_by_date"
	minPeople = 3
	dayFormat = "2006-01-02"
)

type hnState struct {
	Cursor   int64               `json:"cursor"`
	Mentions map[string]*mention `json:"mentions"`
}

type mention struct {
	People []string `json:"p"`
	Months []string `json:"m"`
	Last   string   `json:"l"`
	Ref    string   `json:"r,omitempty"`
}

var searchTerms = []string{"youtube.com", "youtu.be", "arxiv.org", "github.com", "openlibrary.org",
	"amazon.com", "podcasts.apple.com", "open.spotify.com"}

var (
	reHref    = regexp.MustCompile(`href="([^"]+)"`)
	reYouTube = regexp.MustCompile(`(?:youtube\.com/(?:watch\?(?:[^"\s<]*&)?v=|embed/|shorts/|live/)|youtu\.be/)([A-Za-z0-9_-]{11})`)
	reArxiv   = regexp.MustCompile(`arxiv\.org/(?:abs|pdf|html)/(\d{4}\.\d{4,5})`)
	reGitHub  = regexp.MustCompile(`github\.com/([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9._-]{1,100})`)
	reOLib    = regexp.MustCompile(`openlibrary\.org/(works/OL\d+W|books/OL\d+M)`)
	reAmazon  = regexp.MustCompile(`amazon\.[a-z.]{2,6}/(?:[^/\s"<]+/)?(?:dp|gp/product)/(\d{9}[\dX])`)
	reApple   = regexp.MustCompile(`podcasts\.apple\.com/[a-z]{2}/podcast/[^/\s"<]*/id(\d+)(?:\?i=(\d+))?`)
	reSpotify = regexp.MustCompile(`open\.spotify\.com/(episode|show)/([A-Za-z0-9]{22})`)

	githubNotRepo = []string{"orgs", "settings", "features", "sponsors", "marketplace", "topics", "about",
		"pricing", "login", "notifications", "apps", "collections", "explore", "site", "enterprise",
		"security", "users", "search", "trending", "customer-stories", "readme", "contact", "join", "new"}
)

type link struct{ key, ref string }

var linkRules = []struct {
	re   *regexp.Regexp
	link func(m []string) link
}{
	{reYouTube, func(m []string) link { return link{key: "videos|" + m[1]} }},
	{reArxiv, func(m []string) link { return link{key: "papers|arxiv:" + m[1]} }},
	{reGitHub, func(m []string) link {
		if id := repoKey(m[1], m[2]); id != "" {
			return link{key: "github|" + id}
		}
		return link{}
	}},
	{reOLib, func(m []string) link { return link{key: "books|/" + m[1]} }},
	{reAmazon, func(m []string) link { return link{key: "books|isbn:" + m[1]} }},
	{reApple, func(m []string) link {
		if m[2] != "" {
			return link{key: "podcasts|apple:" + m[2], ref: m[1]}
		}
		return link{key: "podcasts|apple-show:" + m[1]}
	}},
	{reSpotify, func(m []string) link { return link{key: "podcasts|spotify:" + m[2], ref: m[1]} }},
}

func repoKey(owner, repo string) string {
	owner = strings.ToLower(owner)
	repo = strings.ToLower(strings.TrimSuffix(strings.TrimRight(repo, "."), ".git"))
	if repo == "" || strings.Contains(owner+repo, "..") {
		return ""
	}
	for _, skip := range githubNotRepo {
		if owner == skip {
			return ""
		}
	}
	return "github.com/" + owner + "/" + repo
}

func extract(comment string) []link {
	var links []link
	seen := map[string]bool{}
	for _, h := range reHref.FindAllStringSubmatch(comment, -1) {
		href := html.UnescapeString(h[1])
		for _, rule := range linkRules {
			for _, m := range rule.re.FindAllStringSubmatch(href, -1) {
				if l := rule.link(m); l.key != "" && !seen[l.key] {
					seen[l.key] = true
					links = append(links, l)
				}
			}
		}
	}
	return links
}

type hit struct {
	ID      string `json:"objectID"`
	Author  string `json:"author"`
	Created int64  `json:"created_at_i"`
	Text    string `json:"comment_text"`
}

func searchAll(term string, from, to int64) ([]hit, error) {
	var all []hit
	for to > from {
		var res struct {
			Hits   []hit `json:"hits"`
			NbHits int   `json:"nbHits"`
		}
		q := url.Values{"query": {term}, "tags": {"comment"}, "hitsPerPage": {"1000"},
			"attributesToRetrieve": {"author,created_at_i,comment_text"}, "attributesToHighlight": {""},
			"numericFilters": {fmt.Sprintf("created_at_i>=%d,created_at_i<%d", from, to)}}
		if err := httpJSON("GET", algolia+"?"+q.Encode(), nil, nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Hits...)
		if len(res.Hits) == 0 || res.NbHits <= len(res.Hits) {
			break
		}
		to = min(res.Hits[len(res.Hits)-1].Created+1, to-1)
	}
	return all, nil
}

func mineHN(st *state, now time.Time, runID string) (map[string][]item, error) {
	hs := st.HN
	if hs.Cursor == 0 {
		hs.Cursor = now.Unix()
		return nil, nil
	}
	done := map[string]bool{}
	for _, term := range searchTerms {
		hits, err := searchAll(term, hs.Cursor, now.Unix())
		if err != nil {
			return nil, err
		}
		for _, h := range hits {
			if h.Author != "" && !done[h.ID] {
				done[h.ID] = true
				hs.record(st, h)
			}
		}
	}
	hs.Cursor = now.Unix()
	fmt.Printf("hn: %d comments scanned, %d links tracked\n", len(done), len(hs.Mentions))
	return hs.promote(st, now, runID), nil
}

func (hs *hnState) record(st *state, h hit) {
	t := time.Unix(h.Created, 0).UTC()
	for _, l := range extract(h.Text) {
		kind, id, _ := strings.Cut(l.key, "|")
		if st.isSeen(kind, id) {
			continue
		}
		m := hs.Mentions[l.key]
		if m == nil {
			m = &mention{Ref: l.ref}
			hs.Mentions[l.key] = m
		}
		m.People = addUnique(m.People, h.Author)
		m.Months = addUnique(m.Months, t.Format("2006-01"))
		m.Last = max(m.Last, t.Format(dayFormat))
	}
}

func (hs *hnState) promote(st *state, now time.Time, runID string) map[string][]item {
	out := map[string][]item{}
	stale := now.AddDate(-1, 0, 0).Format(dayFormat)
	lonely := now.AddDate(0, 0, -90).Format(dayFormat)
	for key, m := range hs.Mentions {
		kind, id, _ := strings.Cut(key, "|")
		switch {
		case st.isSeen(kind, id):
			delete(hs.Mentions, key)
		case len(m.People) < minPeople:
			if m.Last < stale || (len(m.People) == 1 && m.Last < lonely) {
				delete(hs.Mentions, key)
			}
		default:
			it, err := enrich(kind, id, m.Ref)
			if err != nil {
				logf("hn: %s: %v", key, err)
				if gone(err) {
					delete(hs.Mentions, key)
				}
				continue
			}
			delete(hs.Mentions, key)
			it["users"], it["months"], it["_source"] = len(m.People), len(m.Months), "hn"
			isNew := st.markNew(kind, itemID(kind, it), runID)
			st.markNew(kind, id, runID)
			if isNew {
				out[kind] = append(out[kind], it)
			}
		}
	}
	return out
}

func enrich(kind, id, ref string) (item, error) {
	switch kind {
	case "videos":
		var o struct {
			Title      string `json:"title"`
			AuthorName string `json:"author_name"`
		}
		u := "https://www.youtube.com/watch?v=" + id
		if err := httpJSON("GET", "https://www.youtube.com/oembed?format=json&url="+url.QueryEscape(u), nil, nil, &o); err != nil {
			return nil, err
		}
		return item{"vid": id, "url": u, "title": o.Title, "channel": o.AuthorName}, nil
	case "papers":
		return enrichPaper(id)
	case "github":
		var r struct {
			FullName    string `json:"full_name"`
			Description string `json:"description"`
			HTMLURL     string `json:"html_url"`
			Stars       int    `json:"stargazers_count"`
		}
		if err := httpJSON("GET", "https://api.github.com/repos/"+strings.TrimPrefix(id, "github.com/"), nil, githubHeaders(), &r); err != nil {
			return nil, err
		}
		return item{"url": r.HTMLURL, "title": r.FullName, "description": r.Description, "stars": r.Stars}, nil
	case "books":
		return enrichBook(id)
	case "podcasts":
		return enrichPodcast(id, ref)
	}
	return nil, fmt.Errorf("unknown kind %s", kind)
}

func enrichPaper(id string) (item, error) {
	arxivID := strings.TrimPrefix(id, "arxiv:")
	var feed struct {
		Entries []struct {
			Title   string `xml:"title"`
			Summary string `xml:"summary"`
			Authors []struct {
				Name string `xml:"name"`
			} `xml:"author"`
		} `xml:"entry"`
	}
	if err := getXML("https://export.arxiv.org/api/query?id_list="+arxivID, &feed); err != nil {
		return nil, err
	}
	if len(feed.Entries) == 0 || strings.TrimSpace(feed.Entries[0].Title) == "" {
		return nil, &statusError{URL: "arXiv " + arxivID, Code: 404}
	}
	e := feed.Entries[0]
	authors := make([]string, len(e.Authors))
	for i, a := range e.Authors {
		authors[i] = a.Name
	}
	return item{"id": id, "url": "https://arxiv.org/abs/" + arxivID, "title": oneLine(e.Title),
		"authors": authors, "description": truncate(oneLine(e.Summary), 300)}, nil
}

func enrichBook(id string) (item, error) {
	q := url.Values{"fields": {"key,title,author_name"}, "limit": {"1"}}
	switch {
	case strings.HasPrefix(id, "isbn:"):
		q.Set("isbn", strings.TrimPrefix(id, "isbn:"))
	case strings.HasPrefix(id, "/books/"):
		q.Set("q", "edition_key:"+strings.TrimPrefix(id, "/books/"))
	default:
		q.Set("q", "key:"+id)
	}
	var s struct {
		Docs []struct {
			Key    string   `json:"key"`
			Title  string   `json:"title"`
			Author []string `json:"author_name"`
		} `json:"docs"`
	}
	if err := httpJSON("GET", "https://openlibrary.org/search.json?"+q.Encode(), nil, nil, &s); err != nil {
		return nil, err
	}
	if len(s.Docs) == 0 {
		return nil, &statusError{URL: "Open Library " + id, Code: 404}
	}
	d := s.Docs[0]
	return item{"id": d.Key, "url": "https://openlibrary.org" + d.Key, "title": d.Title, "authors": d.Author}, nil
}

func enrichPodcast(id, ref string) (item, error) {
	if sid, ok := strings.CutPrefix(id, "spotify:"); ok {
		link := "https://open.spotify.com/" + ref + "/" + sid
		var o struct {
			Title string `json:"title"`
		}
		if err := httpJSON("GET", "https://open.spotify.com/oembed?url="+url.QueryEscape(link), nil, nil, &o); err != nil {
			return nil, err
		}
		return item{"id": id, "url": link, "title": o.Title}, nil
	}
	episode, isEpisode := strings.CutPrefix(id, "apple:")
	show := ref
	if !isEpisode {
		show = strings.TrimPrefix(id, "apple-show:")
	}
	q := url.Values{"id": {show}}
	if isEpisode {
		q.Set("entity", "podcastEpisode")
		q.Set("limit", "200")
	}
	var r struct {
		Results []struct {
			TrackID        int64  `json:"trackId"`
			TrackName      string `json:"trackName"`
			CollectionName string `json:"collectionName"`
			TrackViewURL   string `json:"trackViewUrl"`
			CollectionURL  string `json:"collectionViewUrl"`
		} `json:"results"`
	}
	if err := httpJSON("GET", "https://itunes.apple.com/lookup?"+q.Encode(), nil, nil, &r); err != nil {
		return nil, err
	}
	if len(r.Results) == 0 {
		return nil, &statusError{URL: "Apple Podcasts " + show, Code: 404}
	}
	showName := r.Results[0].CollectionName
	title, link := showName, r.Results[0].CollectionURL
	for _, e := range r.Results {
		if isEpisode && strconv.FormatInt(e.TrackID, 10) == episode {
			title, link = e.TrackName, e.TrackViewURL
		}
	}
	return item{"id": id, "url": link, "title": title, "authors": []string{showName}}, nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
