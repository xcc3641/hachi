// Command hachi-console is the hachi desktop console. It only puts the
// parts together: the pages (internal/pages) into the shell
// (internal/app), run as a mygo desktop app.
package main

import (
	"fmt"
	"log"
	"os"
	_ "time/tzdata" // query time zones on any Mac

	"github.com/xcc3641/hachi/console/internal/app"
	"github.com/xcc3641/hachi/console/internal/buildinfo"
	"github.com/xcc3641/hachi/console/internal/pages"
)

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "-version") {
		fmt.Printf("hachi-console %s\n", buildinfo.Current().Summary())
		return
	}
	if err := app.Run(pages.All, pages.Home); err != nil {
		log.Fatal(err)
	}
}
