package snort

import (
	"os"
	"testing"

	"github.com/sreday/badger/pkg/picjob"
)

// The picture worker is this same binary started as a worker: the tests'
// picture jobs run in real child processes, as on the server.
func TestMain(m *testing.M) {
	picjob.MaybeWorker()
	os.Setenv("BADGER_PICTURE_SCOPE", "off") // plain children: the same on every machine
	os.Exit(m.Run())
}
