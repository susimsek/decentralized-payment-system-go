package main

import (
	"net/http"
	"os"
	"time"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) != 1 {
		return 2
	}
	client := http.Client{Timeout: 2 * time.Second}
	response, err := client.Get(args[0]) // #nosec G704 -- the operator supplies the probe URL
	if err != nil {
		return 1
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
