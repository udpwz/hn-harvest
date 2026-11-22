package main

import (
	"fmt"
	"os"
)

const usage = `usage:
  hn-harvest scrape [-state state/state.json] [-out out]
  hn-harvest sync | status | render
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "scrape":
		err = scrape(os.Args[2:])
	case "sync":
		err = newIndexer().sync()
	case "status":
		err = newIndexer().status()
	case "render":
		err = newIndexer().render()
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		logf("error: %v", err)
		os.Exit(1)
	}
}
