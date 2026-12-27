/*
Copyright 2026 The KubeVela Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cli

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/util"
)

func TestWriteLogLineRawKeepsBytes(t *testing.T) {
	old := logsOutIsTerminal
	logsOutIsTerminal = func(io.Writer) bool { return false }
	t.Cleanup(func() { logsOutIsTerminal = old })
	line := "progress 50%\r\x1b[2Kprogress 100%\n"

	var raw bytes.Buffer
	writeLogLine(util.IOStreams{Out: &raw}, "raw", line)
	require.Equal(t, line, raw.String(), "-o raw must print the container's bytes unchanged")

	var def bytes.Buffer
	writeLogLine(util.IOStreams{Out: &def}, "default", line)
	require.NotContains(t, def.String(), "\x1b[2K", "default output escapes cursor/erase sequences")
}

// On a terminal -o raw is read, not piped, so pod log text cannot drive the
// terminal; the CLI's colour sequences and line ends stay.
func TestWriteLogLineRawEscapesOnTerminal(t *testing.T) {
	old := logsOutIsTerminal
	logsOutIsTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { logsOutIsTerminal = old })

	var out bytes.Buffer
	writeLogLine(util.IOStreams{Out: &out}, "raw", "\x1b[32mok\x1b[0m\r\x1b[2K\x1b]0;t\x07done\r\n")
	require.Equal(t, "\x1b[32mok\x1b[0m\\u000d\\u001b[2K\\u001b]0;t\\u0007done\r\n", out.String())
}

func TestWriteLogLinesEndsWithTheLastLine(t *testing.T) {
	out := &bytes.Buffer{}
	logC := make(chan string, 2)
	logC <- "one"
	logC <- "two"
	close(logC)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	(&Args{Output: "raw"}).writeLogLines(ctx, util.IOStreams{Out: out, ErrOut: out}, logC, nil)
	require.NoError(t, ctx.Err(), "it ends with the channel, not with the context")
	require.Equal(t, "onetwo", out.String())
}
