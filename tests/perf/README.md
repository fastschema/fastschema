# Load test

`perf` runs a real FastSchema server with a large database and measures the requests
that most apps send. The server also needs the CPU for other work, so run the two
commands on different CPUs, and change only one thing between two runs.

```bash
go build -o /tmp/perf ./tests/perf
/tmp/perf seed -dir /tmp/perf-data -posts 100000

PERF_PPROF=127.0.0.1:9000 taskset -c 0-3 /tmp/perf serve -dir /tmp/perf-data &
taskset -c 4-7 /tmp/perf load -url http://127.0.0.1:8000 -pid $! -d 3s
```

- `-run` and `-skip` select the scenarios by name. The scenarios of the plugin are
  skipped by default. They need data that was created with `seed -plugin`, which is
  slow: use fewer posts.
- The `DB_*` variables select another database, for `seed` and for `serve`.
- `PERF_PPROF` serves the profiles of `net/http/pprof`. `PERF_CONTENTION=1` also
  records the mutex and block profiles.

## Compare two versions

The results have the format of Go benchmarks. Run both versions in turns, at least
eight times, because other programs change the results more than most improvements:

```bash
for i in $(seq 8); do
  for version in old new; do
    taskset -c 0-3 ./$version serve -dir /tmp/perf-data & pid=$!
    until curl -sf -o /dev/null http://127.0.0.1:8000/api/config/brand; do sleep 0.1; done
    taskset -c 4-7 ./new load -pid $pid -run '^(list|detail)$' >> $version.txt
    kill $pid; wait $pid
  done
done
benchstat old.txt new.txt
```

`cpu-ns/op` is the CPU time of the server for each request, and does not include the
time of a database server. It varies less than the time of the requests, but its
resolution is 10 ms, so a scenario needs enough requests.
