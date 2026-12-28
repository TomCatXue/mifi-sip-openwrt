package main

import (
	"os"

	"github.com/HaoQiUK/yakphone-push/go/internal/push"
)

func main() {
	os.Exit(push.RunMessage())
}
