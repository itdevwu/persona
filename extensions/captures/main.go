// Command captures runs the standalone quick-capture inbox over the extension protocol.
//
// When the hub advertises structured records and grants the five exact collections, initialization publishes the
// durable RecordStore adapter. Without that capability or consent the running package reports saving as unavailable
// rather than acknowledging a write into process memory.
//
//persona:layer application
package main

import (
	"context"
	"log"
)

func main() {
	if err := Run(context.Background(), ""); err != nil {
		log.Fatal(err)
	}
}
