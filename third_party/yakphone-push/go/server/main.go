package main

import (
	"github.com/HaoQiUK/yakphone-push/go/internal/push"
	"os"
)

func main() {
	os.Exit(push.RunServer())
}
