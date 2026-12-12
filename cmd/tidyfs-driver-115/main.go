package main

import (
	"fmt"
	"os"

	"github.com/winstonfly/tidyfs-driver-115/internal/driver115"
	"github.com/winstonfly/tidyfs-driver-115/internal/tsp"
)

func main() {
	if err := tsp.ServeStdio(driver115.New()); err != nil {
		fmt.Fprintf(os.Stderr, "tidyfs-driver-115 fatal: %v\n", err)
		os.Exit(1)
	}
}
