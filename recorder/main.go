// The standalone binary remains a supported compatibility entrypoint.
package main

import (
	"fmt"
	"os"

	recorder "github.com/Starfie1d1272/zashboard/recorder/core"
)

func main() {
	if e := recorder.Run(os.Args[1:], os.Stdout); e != nil {
		fmt.Fprintln(os.Stderr, "zashboard-recorder:", e)
		os.Exit(recorder.ExitCode(e))
	}
}
