package auth

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

type fakeCall struct {
	path    string
	args    []string
	streams Streams
}

type fakeExecutor struct {
	paths     map[string]string
	responses map[string]string
	errors    map[string]error
	calls     []fakeCall
}

func (f *fakeExecutor) LookPath(file string) (string, error) {
	path, ok := f.paths[file]
	if !ok {
		return "", errors.New("not found")
	}
	return path, nil
}

func (f *fakeExecutor) Run(_ context.Context, path string, args []string, streams Streams) error {
	key := path + " " + strings.Join(args, " ")
	f.calls = append(f.calls, fakeCall{path: path, args: append([]string(nil), args...), streams: streams})
	if output := f.responses[key]; output != "" && streams.Stdout != nil {
		_, _ = io.WriteString(streams.Stdout, output)
	}
	return f.errors[key]
}

func TestLoginDelegatesExactOfficialCLICommandsAndStreams(t *testing.T) {
	executor := &fakeExecutor{paths: map[string]string{
		"codex":  "/bin/codex",
		"claude": "/bin/claude",
	}}
	manager := NewManager(executor)
	stdin := strings.NewReader("input owned by official CLI")
	stdout := &strings.Builder{}
	stderr := &strings.Builder{}
	streams := Streams{Stdin: stdin, Stdout: stdout, Stderr: stderr}

	if err := manager.Login(context.Background(), Codex, streams); err != nil {
		t.Fatal(err)
	}
	if err := manager.Login(context.Background(), Claude, streams); err != nil {
		t.Fatal(err)
	}

	wantArgs := [][]string{{"login"}, {"auth", "login", "--claudeai"}}
	if len(executor.calls) != len(wantArgs) {
		t.Fatalf("calls = %d", len(executor.calls))
	}
	for i, want := range wantArgs {
		call := executor.calls[i]
		if !reflect.DeepEqual(call.args, want) {
			t.Fatalf("call %d args = %#v, want %#v", i, call.args, want)
		}
		if call.streams.Stdin != stdin || call.streams.Stdout != stdout || call.streams.Stderr != stderr {
			t.Fatalf("call %d did not receive passthrough streams", i)
		}
	}
}

func TestLogoutDelegatesExactOfficialCLICommands(t *testing.T) {
	executor := &fakeExecutor{paths: map[string]string{
		"codex":  "/bin/codex",
		"claude": "/bin/claude",
	}}
	manager := NewManager(executor)
	if err := manager.Logout(context.Background(), Codex, Streams{}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Logout(context.Background(), Claude, Streams{}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"logout"}, {"auth", "logout"}}
	for i := range want {
		if !reflect.DeepEqual(executor.calls[i].args, want[i]) {
			t.Fatalf("call %d args = %#v, want %#v", i, executor.calls[i].args, want[i])
		}
	}
}

func TestStatusRedactsRawProviderOutput(t *testing.T) {
	executor := &fakeExecutor{
		paths: map[string]string{"codex": "/bin/codex", "claude": "/bin/claude"},
		responses: map[string]string{
			"/bin/codex login status":        "Logged in using ChatGPT as private@example.com",
			"/bin/claude auth status --json": `{"loggedIn":true,"authMethod":"oauth","email":"secret@example.com","orgUUID":"secret-org"}`,
		},
	}
	statuses := NewManager(executor).Status(context.Background())
	if len(statuses) != 2 {
		t.Fatalf("statuses = %d", len(statuses))
	}
	if !statuses[0].LoggedIn || statuses[0].Method != "chatgpt" {
		t.Fatalf("codex status = %#v", statuses[0])
	}
	if !statuses[1].LoggedIn || statuses[1].Method != "claude-subscription" {
		t.Fatalf("claude status = %#v", statuses[1])
	}
	for _, status := range statuses {
		serialized := status.Provider + Provider(status.Method) + Provider(status.Error)
		if strings.Contains(string(serialized), "example.com") || strings.Contains(string(serialized), "secret-org") {
			t.Fatalf("status leaked provider output: %#v", status)
		}
	}
}

func TestStatusReportsMissingCLIWithoutRawError(t *testing.T) {
	statuses := NewManager(&fakeExecutor{paths: map[string]string{}}).Status(context.Background())
	for _, status := range statuses {
		if status.Available || status.LoggedIn || status.Error != "CLI not found in PATH" {
			t.Fatalf("status = %#v", status)
		}
	}
}

func TestBoundedBufferDiscardsExcessOutput(t *testing.T) {
	buffer := newBoundedBuffer(4)
	n, err := buffer.Write([]byte("sensitive-output"))
	if err != nil {
		t.Fatal(err)
	}
	if n != len("sensitive-output") {
		t.Fatalf("reported write length = %d", n)
	}
	if got := buffer.String(); got != "sens" {
		t.Fatalf("buffer = %q", got)
	}
}
