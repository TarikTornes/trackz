package main

import (
	"os"

	"github.com/TarikTornes/trackz/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
