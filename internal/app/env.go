package app

import (
	"os"
	"sync"
)

func env(key string) string { return os.Getenv(key) }

// renewing holds one lock per account whose token is being renewed.
var renewing sync.Map
