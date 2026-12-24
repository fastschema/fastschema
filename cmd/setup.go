package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"time"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/joho/godotenv"
)

// runningServer returns the URL of the FastSchema server that runs on this machine
// with the port of the app in the directory, or an empty string.
func runningServer(dir string) string {
	// The app is not created yet, because that can already change the database.
	file, _ := godotenv.Read(filepath.Join(dir, "data", ".env"))
	env := func(name, fallback string) string {
		if value := utils.Env(name); value != "" {
			return value
		}
		if value := file[name]; value != "" {
			return value
		}
		return fallback
	}

	url := "http://127.0.0.1:" + env("APP_PORT", "8000")
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url + "/" + env("APP_API_BASE_NAME", "api") + "/auth/methods")
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()

	// Other programs can use the port, too.
	var body struct {
		Data json.RawMessage `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil || body.Data == nil {
		return ""
	}

	return url
}
