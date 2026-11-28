// Command hachi-console is the hachi desktop console. It only puts the
// parts together: the pages (internal/pages) into the shell
// (internal/app), run as a mygo desktop app.
package main

import (
	"log"
	_ "time/tzdata" // query time zones on any Mac

	"github.com/xcc3641/hachi/console/internal/app"
	"github.com/xcc3641/hachi/console/internal/pages"
)

func main() {
	if err := app.Run(pages.All, pages.Home); err != nil {
		log.Fatal(err)
	}
}
