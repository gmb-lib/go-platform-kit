package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const (
	// secretFileSuffix ends the name of a variable that holds the path of a
	// secret's file, not the secret itself.
	secretFileSuffix = "_FILE"

	// secretFileWaitEnv sets how long the start waits for those files.
	secretFileWaitEnv = "SECRET_FILE_WAIT"

	defaultSecretFileWait = 30 * time.Second
	secretFilePoll        = 100 * time.Millisecond

	// healthCommand is the framework's command that asks a running service how it is.
	// A container's health check runs it, with less time than the start may wait.
	healthCommand = "health"
)

// systemFiles are variables of the operating system and the Go runtime that end
// in _FILE and name no secret of the service.
var systemFiles = []string{"SSL_CERT_FILE"}

// secretFileNotice is where the start says what it waits for. The logger does not
// exist yet: its own settings are still to be read.
var secretFileNotice io.Writer = os.Stderr

// Option changes how New prepares the base configuration.
type Option func(*BaseConfiguration)

// WithoutWaitFor names variables (as they stand in the environment, with their
// _FILE) whose file the start does not wait for: the ones the service can run
// without.
func WithoutWaitFor(names ...string) Option {
	return func(c *BaseConfiguration) {
		c.notWaitedFor = append(c.notWaitedFor, names...)
	}
}

// waitForSecretFiles holds the start back until every file named by a <NAME>_FILE
// variable is there and has content, at most for SECRET_FILE_WAIT. The agent that
// writes the files is often started together with the service, and whichever comes
// first is chance: a service that comes first would read "not set" and end.
//
// It decides nothing. A file that never comes is read as before, and the service's
// own validation says whether it can run without it. The health command loads the
// same configuration and never waits: a service that runs without one of its files
// would otherwise be reported as not healthy.
func (c *BaseConfiguration) waitForSecretFiles(v *viper.Viper) {
	wait := v.GetDuration("secret_file_wait")

	missing := c.missingSecretFiles()
	if len(missing) == 0 || wait <= 0 || slices.Contains(os.Args, healthCommand) {
		return
	}

	_, _ = fmt.Fprintf(secretFileNotice, "waiting up to %s for files that are not there yet: %s\n",
		wait, strings.Join(missing, ", "))

	started := time.Now()

	for time.Since(started) < wait {
		time.Sleep(min(secretFilePoll, wait-time.Since(started)))

		if missing = c.missingSecretFiles(); len(missing) == 0 {
			_, _ = fmt.Fprintf(secretFileNotice, "the files are there after %s\n",
				time.Since(started).Round(secretFilePoll))

			return
		}
	}

	_, _ = fmt.Fprintf(secretFileNotice, "still missing or empty after %s, going on without: %s\n",
		wait, strings.Join(missing, ", "))
}

// missingSecretFiles lists the variables whose file is absent or empty, sorted. A
// variable whose value is given directly is not listed, since that value wins over
// the file; nor is a path that exists and cannot be read, which waiting does not
// mend.
func (c *BaseConfiguration) missingSecretFiles() []string {
	var missing []string

	for _, entry := range os.Environ() {
		name, path, _ := strings.Cut(entry, "=")

		secret, isFile := strings.CutSuffix(name, secretFileSuffix)
		if !isFile || secret == "" || path == "" || os.Getenv(secret) != "" ||
			slices.Contains(systemFiles, name) || slices.Contains(c.notWaitedFor, name) {
			continue
		}

		content, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && strings.TrimSpace(string(content)) == "") {
			missing = append(missing, name)
		}
	}

	slices.Sort(missing)

	return missing
}
