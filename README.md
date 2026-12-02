# hn-harvest

Monthly harvest of what Hacker News recommends: videos, books, papers, podcasts and GitHub
repositories. Each month's new items are published as a GitHub Release.

## Sources

- **HackerTube** ([hacker-tube.org](https://hacker-tube.org)): curated videos, books, papers,
  podcasts and repositories recommended in HN comments.
- **Hacker News comments**, through the [Algolia HN Search API](https://hn.algolia.com/api):
  every comment since the last run is scanned for links (YouTube, arXiv, GitHub, Open Library,
  Amazon ISBNs, Apple Podcasts, Spotify). A link is published once three different people
  have mentioned it.

## Release format

Each release `run-YYYY-MM-DD` holds one JSON-lines file per kind (`videos`, `books`, `papers`,
`podcasts`, `github`) with only the items first seen in that run, plus `manifest.json`.
A kind with no new items has no file; its count in the manifest is 0:

```json
{"run_id": "2026-12-01", "created": "...", "initial_feed": false,
 "counts": {"videos": 12, "books": 1, "papers": 0, "podcasts": 0, "github": 3}}
```

Each line is the source record plus `_kind`, `_id` and `_run`. Months with nothing new publish
no release.

## State

`state/state.json` is the trace of the harvest: every id already published per kind, the
HackerTube `etag`/`asof`, the HN comment cursor and the links still waiting for enough
mentions.

## Usage

One Go binary, standard library only:

```
hn-harvest scrape [-state state/state.json] [-out out]
hn-harvest sync | status | render
```

`scrape` runs in GitHub Actions on the 1st of every month. `sync` downloads new releases and
indexes them into self-hosted services; it ships as the `ghcr.io/udpwz/hn-harvest` image.

## Purpose

This project exists to feed my HomeLab.
