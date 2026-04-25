package main

import (
	"log"
	"os"

	"github.com/bbw9n/golem/internal/lsp"
)

func main() {
	logger := log.New(os.Stderr, "golem-ls: ", log.LstdFlags|log.Lmicroseconds)
	server := lsp.NewServer(os.Stdin, os.Stdout, logger)
	if err := server.Run(); err != nil {
		logger.Printf("server stopped: %v", err)
		os.Exit(1)
	}
}
