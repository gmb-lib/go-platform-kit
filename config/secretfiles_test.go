package config

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-quicktest/qt"
)

// cleanEnvironment drops every <NAME>_FILE of the machine the test runs on, so that
// only what the test names is looked at, and collects what the start says.
func cleanEnvironment(t *testing.T) *bytes.Buffer {
	t.Helper()

	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasSuffix(name, secretFileSuffix) {
			t.Setenv(name, "")
		}
	}

	t.Setenv("SERVICE_NAME", "document-svc")

	said := &bytes.Buffer{}
	secretFileNotice = said

	t.Cleanup(func() { secretFileNotice = os.Stderr })

	return said
}

// absent is a path in a folder that exists, where nothing has been written.
func absent(t *testing.T) string {
	t.Helper()

	return filepath.Join(t.TempDir(), "secret")
}

func write(t *testing.T, path, content string) {
	t.Helper()
	qt.Assert(t, qt.IsNil(os.WriteFile(path, []byte(content), 0o600)))
}

// load loads the configuration the way a server does at its start, and says how long
// it took. It runs in a bubble whose clock moves only while everything sleeps.
func load(t *testing.T, c *BaseConfiguration) (time.Duration, error) {
	t.Helper()

	started := time.Now()
	err := c.Load(nil, c, "production")

	return time.Since(started), err
}

func TestTheStartWaitsForASecretFileThatIsStillToBeWritten(t *testing.T) {
	said := cleanEnvironment(t)
	path := absent(t)
	t.Setenv("CACHE_PASSWORD_FILE", path)

	synctest.Test(t, func(t *testing.T) {
		go func() {
			time.Sleep(5 * time.Second)
			write(t, path, "from-the-file\n")
		}()

		c := New()
		took, err := load(t, c)

		qt.Assert(t, qt.IsNil(err))
		// The framework reads its cache password from that file: it has it.
		qt.Check(t, qt.Equals(c.Cache.Password, "from-the-file"))
		qt.Check(t, qt.IsTrue(took >= 5*time.Second && took <= 5*time.Second+secretFilePoll), qt.Commentf("%s", took))
	})

	qt.Check(t, qt.StringContains(said.String(), "waiting up to 30s"))
	qt.Check(t, qt.StringContains(said.String(), "CACHE_PASSWORD_FILE"))
	qt.Check(t, qt.StringContains(said.String(), "the files are there after 5"))
	// The variable is named, never where the file lies or what it holds.
	qt.Check(t, qt.IsFalse(strings.Contains(said.String(), path)))
	qt.Check(t, qt.IsFalse(strings.Contains(said.String(), "from-the-file")))
}

func TestAnEmptySecretFileIsNotThereYet(t *testing.T) {
	cleanEnvironment(t)

	path := absent(t)
	write(t, path, " \n")
	t.Setenv("CACHE_PASSWORD_FILE", path)

	synctest.Test(t, func(t *testing.T) {
		go func() {
			time.Sleep(2 * time.Second)
			write(t, path, "written")
		}()

		c := New()
		took, err := load(t, c)

		qt.Assert(t, qt.IsNil(err))
		qt.Check(t, qt.Equals(c.Cache.Password, "written"))
		qt.Check(t, qt.IsTrue(took >= 2*time.Second), qt.Commentf("%s", took))
	})
}

func TestTheStartWaitsForEverySecretFile(t *testing.T) {
	cleanEnvironment(t)

	first, second := absent(t), absent(t)
	t.Setenv("CACHE_PASSWORD_FILE", first)
	t.Setenv("SERVICE_CLIENT_SECRET_FILE", second)

	synctest.Test(t, func(t *testing.T) {
		go func() {
			time.Sleep(time.Second)
			write(t, first, "one")
			time.Sleep(3 * time.Second)
			write(t, second, "two")
		}()

		took, err := load(t, New())

		qt.Assert(t, qt.IsNil(err))
		qt.Check(t, qt.IsTrue(took >= 4*time.Second && took < 5*time.Second), qt.Commentf("%s", took))
	})
}

// Thirty seconds, or what the setting says, and no longer. A file that comes later, or
// never, is left to the validation of the service.
func TestTheWaitEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		comesAfter time.Duration
		setting    string
		wait       time.Duration
		password   string
	}{
		"just in time":        {comesAfter: 29900 * time.Millisecond, wait: 30 * time.Second, password: "written"},
		"too late":            {comesAfter: 30100 * time.Millisecond, wait: 30 * time.Second},
		"never":               {comesAfter: time.Hour, wait: 30 * time.Second},
		"a shorter setting":   {comesAfter: time.Hour, setting: "2s", wait: 2 * time.Second},
		"a longer setting":    {comesAfter: 44950 * time.Millisecond, setting: "1m", wait: 45 * time.Second, password: "written"},
		"below one look":      {comesAfter: time.Hour, setting: "30ms", wait: 30 * time.Millisecond},
		"the wait turned off": {comesAfter: time.Second, setting: "0", wait: 0},
	} {
		t.Run(name, func(t *testing.T) {
			said := cleanEnvironment(t)
			path := absent(t)
			t.Setenv("CACHE_PASSWORD_FILE", path)
			t.Setenv(secretFileWaitEnv, tc.setting)

			synctest.Test(t, func(t *testing.T) {
				comes := time.AfterFunc(tc.comesAfter, func() { write(t, path, "written") })
				defer comes.Stop()

				c := New()
				took, err := load(t, c)

				qt.Assert(t, qt.IsNil(err))
				qt.Check(t, qt.Equals(c.Cache.Password, tc.password))
				qt.Check(t, qt.IsTrue(took <= tc.wait), qt.Commentf("%s", took))
				qt.Check(t, qt.IsTrue(took > tc.wait-2*secretFilePoll), qt.Commentf("%s", took))
			})

			gaveUp := strings.Contains(said.String(), "still missing or empty after")
			qt.Check(t, qt.Equals(gaveUp, tc.password == "" && tc.wait > 0), qt.Commentf("%s", said))
		})
	}
}

func TestTheStartDoesNotWaitWhereNothingIsMissing(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T) *BaseConfiguration{
		"no file is named": func(*testing.T) *BaseConfiguration { return New() },
		"the file is there": func(t *testing.T) *BaseConfiguration {
			path := absent(t)
			write(t, path, "written")
			t.Setenv("CACHE_PASSWORD_FILE", path)

			return New()
		},
		"the value is given directly and wins": func(t *testing.T) *BaseConfiguration {
			t.Setenv("CACHE_PASSWORD_FILE", absent(t))
			t.Setenv("CACHE_PASSWORD", "direct")

			return New()
		},
		"the service can do without it": func(t *testing.T) *BaseConfiguration {
			t.Setenv("FIRST_PERSON_FILE", absent(t))
			t.Setenv("WELCOME_TEXT_FILE", absent(t))

			return New(WithoutWaitFor("FIRST_PERSON_FILE"), WithoutWaitFor("WELCOME_TEXT_FILE"))
		},
		"the system's own": func(t *testing.T) *BaseConfiguration {
			t.Setenv("SSL_CERT_FILE", absent(t))

			return New()
		},
		"a path that cannot be read as a file": func(t *testing.T) *BaseConfiguration {
			t.Setenv("CACHE_PASSWORD_FILE", t.TempDir())

			return New()
		},
		"the health command asks a running service": func(t *testing.T) *BaseConfiguration {
			t.Setenv("CACHE_PASSWORD_FILE", absent(t))

			args := os.Args
			os.Args = []string{"/server", "health"}

			t.Cleanup(func() { os.Args = args })

			return New()
		},
		"a variable that names no secret": func(t *testing.T) *BaseConfiguration {
			t.Setenv("_FILE", absent(t))
			t.Setenv("FILE_STORE", absent(t))

			return New()
		},
	} {
		t.Run(name, func(t *testing.T) {
			said := cleanEnvironment(t)
			c := prepare(t)

			synctest.Test(t, func(t *testing.T) {
				took, err := load(t, c)

				qt.Assert(t, qt.IsNil(err))
				qt.Check(t, qt.Equals(took, 0))
			})

			qt.Check(t, qt.Equals(said.String(), ""))
		})
	}
}

// The command that serves is no health check, whatever its name.
func TestTheServingCommandWaits(t *testing.T) {
	cleanEnvironment(t)
	t.Setenv("CACHE_PASSWORD_FILE", absent(t))

	args := os.Args

	t.Cleanup(func() { os.Args = args })

	for _, command := range [][]string{{"/server"}, {"/server", "web"}, {"/srv/health/server", "web"}} {
		os.Args = command

		synctest.Test(t, func(t *testing.T) {
			took, err := load(t, New())

			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.Equals(took, defaultSecretFileWait), qt.Commentf("%v", command))
		})
	}
}

// One file the service can do without does not free the start from the others.
func TestTheOtherFilesAreStillWaitedFor(t *testing.T) {
	said := cleanEnvironment(t)

	t.Setenv("FIRST_PERSON_FILE", absent(t))
	t.Setenv("CACHE_PASSWORD_FILE", absent(t))
	t.Setenv("BROKER_TLS_KEY_FILE", absent(t))

	synctest.Test(t, func(t *testing.T) {
		took, err := load(t, New(WithoutWaitFor("FIRST_PERSON_FILE")))

		qt.Assert(t, qt.IsNil(err))
		qt.Check(t, qt.Equals(took, defaultSecretFileWait))
	})

	qt.Check(t, qt.StringContains(said.String(), "BROKER_TLS_KEY_FILE, CACHE_PASSWORD_FILE\n"))
	qt.Check(t, qt.IsFalse(strings.Contains(said.String(), "FIRST_PERSON_FILE")))
}

func TestAWaitThatIsNoDurationStopsTheStart(t *testing.T) {
	for _, setting := range []string{"soon", "30", "-1s"} {
		t.Run(setting, func(t *testing.T) {
			cleanEnvironment(t)
			t.Setenv(secretFileWaitEnv, setting)

			secretFileNotice = io.Discard

			synctest.Test(t, func(t *testing.T) {
				took, err := load(t, New())

				qt.Check(t, qt.IsNotNil(err))
				qt.Check(t, qt.Equals(took, 0))
			})
		})
	}
}
