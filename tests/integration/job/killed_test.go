package job

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	jobservice "github.com/fastschema/fastschema/services/job"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const processEnv = "JOB_TEST_PROCESS"

// TestMain is also the process that is killed.
func TestMain(m *testing.M) {
	if input := os.Getenv(processEnv); input != "" {
		runProcess(input)
		return
	}
	os.Exit(h.Run(m))
}

type processInput struct {
	Plugin string
	Config map[string]string
	Dir    string
}

// runProcess is an instance that begins a run at 3:01 and never ends it.
func runProcess(text string) {
	input := processInput{}
	if err := json.Unmarshal([]byte(text), &input); err != nil {
		panic(err)
	}
	c := input.Config
	client := u.Must(entdbadapter.NewClient(&db.Config{
		Driver: c["driver"], Name: c["name"], User: c["user"], Pass: c["pass"], Host: c["host"], Port: c["port"],
		MigrationMode: "manual", MigrationDir: input.Dir, Logger: logger.CreateMockLogger(true),
	}, u.Must(schema.NewBuilderFromDir(input.Dir, fs.SystemSchemaTypes...))))

	w := newWorld()
	i := &instance{client: client, log: &testLog{MockLogger: logger.CreateMockLogger(true)}}
	i.JobService = jobservice.New(i)
	d := &database{plugin: input.Plugin}
	i.Configure([]jobservice.Job{d.newJob("* * * * *", "killed", func(context.Context) error {
		fmt.Println("running")
		select {}
	})}, jobservice.Options{Clock: w.clock(0)})
	i.Start()
	w.add(30 * time.Second)
	// The process also ends if nobody kills it.
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		w.add(0)
	}
}

func testKilledInstance(t *testing.T, d *database) {
	config := d.config
	input := u.Must(json.Marshal(processInput{Plugin: d.plugin, Dir: t.TempDir(), Config: map[string]string{
		"driver": config.Driver, "name": config.Name, "user": config.User, "pass": config.Pass, "host": config.Host, "port": config.Port,
	}}))
	process := exec.CommandContext(t.Context(), u.Must(os.Executable()))
	process.Env = append(os.Environ(), processEnv+"="+string(input))
	process.Stderr = os.Stderr
	output, err := process.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, process.Start())
	lines := bufio.NewScanner(output)
	require.True(t, lines.Scan(), "the process has ended")
	require.Equal(t, "running", lines.Text())
	require.Equal(t, "running", d.row(t, "killed").State)
	require.NoError(t, process.Process.Kill())
	_ = process.Wait()

	w, job := newWorld(), d.newJob("* * * * *", "killed", nil)
	w.add(time.Minute) // 3:01:30
	i := startInstance(t, d.first, w.clock(0), 4, job)
	w.add(time.Minute) // 3:02:30, when the lease ends
	w.idle(t, d, "killed")
	assert.Empty(t, job.all())
	for range 2 {
		w.add(time.Minute)
		w.idle(t, d)
	}
	assert.Equal(t, []int{3, 4}, job.minutes())
	assert.Len(t, i.log.with("skipped, because the last run still goes on"), 1)
	assert.Len(t, i.log.with("the last run has no result, because its instance of the app has stopped"), 1)
	assert.Equal(t, "success", d.row(t, "killed").State)
}
