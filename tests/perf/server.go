package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	_ "net/http/pprof" //nolint:gosec // only served on PERF_PPROF
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	appfs "github.com/fastschema/fastschema/fs"
	toolservice "github.com/fastschema/fastschema/services/tool"
)

const (
	adminName    = "admin"
	editorName   = "editor"
	userPassword = "perf-password"
)

//go:embed data
var dataFiles embed.FS

// copyData copies the schemas, and the plugin if it is wanted, to the app directory.
func copyData(dir string, plugin bool) error {
	return fs.WalkDir(dataFiles, "data", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || (!plugin && strings.HasPrefix(path, "data/plugins/")) {
			return nil
		}

		content, err := dataFiles.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o600)
	})
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	dir := flags.String("dir", "", "directory of the app")
	_ = flags.Parse(args)

	if address := os.Getenv("PERF_PPROF"); address != "" {
		if os.Getenv("PERF_CONTENTION") != "" {
			runtime.SetMutexProfileFraction(5)
			runtime.SetBlockProfileRate(10_000)
		}
		go func() { fmt.Fprintln(os.Stderr, http.ListenAndServe(address, nil)) }() //nolint:gosec
	}

	app, err := fastschema.New(&appfs.Config{Dir: *dir, HideResourcesInfo: true})
	if err != nil {
		return err
	}

	return app.Start()
}

func seed(args []string) error {
	flags := flag.NewFlagSet("seed", flag.ExitOnError)
	dir := flags.String("dir", "", "directory of the app")
	posts := flags.Int("posts", 100_000, "number of posts")
	plugin := flags.Bool("plugin", false, "install the plugin")
	_ = flags.Parse(args)

	if err := copyData(*dir, *plugin); err != nil {
		return err
	}

	app, err := fastschema.New(&appfs.Config{Dir: *dir, HideResourcesInfo: true})
	if err != nil {
		return err
	}
	defer func() { _ = app.Shutdown() }()

	ctx := context.Background()
	if err := toolservice.Setup(ctx, app.DB(), app.Logger(), adminName, "admin@example.com", userPassword); err != nil {
		return err
	}
	if err := seedEditor(ctx, app.DB()); err != nil {
		return err
	}

	return seedContent(ctx, app.DB(), *posts)
}

// seedEditor creates a user whose permissions are checked, unlike those of an admin.
func seedEditor(ctx context.Context, client db.Client) error {
	role, err := db.Builder[*appfs.Role](client).Where(db.EQ("name", appfs.RoleUser.Name)).First(ctx)
	if err != nil {
		return err
	}
	for _, resource := range []string{"api.content.*", "api.realtime.*", "api.file.*"} {
		if _, err := db.Create[*appfs.Permission](ctx, client, appfs.Map{
			"role_id": role.ID, "resource": resource, "value": "allow",
		}); err != nil {
			return err
		}
	}

	_, err = db.Create[*appfs.User](ctx, client, appfs.Map{
		"username": editorName, "email": "editor@example.com", "password": userPassword,
		"provider": "local", "active": true, "roles": []*entity.Entity{entity.New(role.ID)},
	})
	return err
}

func seedContent(ctx context.Context, client db.Client, posts int) error {
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec
	words := strings.Fields("lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor " +
		"incididunt ut labore et dolore magna aliqua")
	text := func(count int) string {
		result := make([]string, count)
		for i := range result {
			result[i] = words[random.IntN(len(words))]
		}
		return strings.Join(result, " ")
	}

	names := func(schemaName string, count int) (ids []any, err error) {
		return ids, db.WithTx(client, ctx, func(tx db.Client) error {
			model, err := tx.Model(schemaName)
			if err != nil {
				return err
			}
			for i := range count {
				id, err := model.Create(ctx, entity.New().Set("name", fmt.Sprintf("%s %d", schemaName, i)))
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			return nil
		})
	}
	categories, err := names("category", 200)
	if err != nil {
		return err
	}
	tags, err := names("tag", 1000)
	if err != nil {
		return err
	}

	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	statuses := []string{"draft", "review", "done"}
	const batch = 1000
	for first := 0; first < posts; first += batch {
		if err := db.WithTx(client, ctx, func(tx db.Client) error {
			model, err := tx.Model("post")
			if err != nil {
				return err
			}
			for i := first; i < min(first+batch, posts); i++ {
				from := random.IntN(len(tags) - 3)
				if _, err := model.Create(ctx, entity.New().
					Set("title", fmt.Sprintf("%s %d", text(5), i)).
					Set("slug", fmt.Sprintf("post-%d", i)).
					Set("body", text(120)).
					Set("views", random.IntN(10_000)).
					Set("rating", float64(random.IntN(50))/10).
					Set("published", random.IntN(2) == 0).
					Set("status", statuses[random.IntN(len(statuses))]).
					Set("meta", map[string]any{"source": "import", "score": random.IntN(100), "labels": []string{"a", "b"}}).
					Set("published_at", start.Add(time.Duration(i)*time.Minute)).
					Set("category", entity.New(categories[random.IntN(len(categories))])).
					Set("tags", []*entity.Entity{
						entity.New(tags[from]), entity.New(tags[from+1]), entity.New(tags[from+2]),
					})); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}

	return nil
}
