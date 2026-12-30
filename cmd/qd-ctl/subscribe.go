package main

import (
	"fmt"
	"os"

	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/qdcrypt"
)

func subscribe(statePath, raw string) {
	link, err := clientstate.ParseLink(raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}

	db, err := clientstate.Open(statePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "state: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()

	if _, err := db.ImportLink(link, true); err != nil {
		fmt.Fprintf(os.Stderr, "subscription: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("subscribed, session %d, %d entrypoint(s)\n",
		qdcrypt.SessionID(link.Key), len(link.Endpoints))
}
