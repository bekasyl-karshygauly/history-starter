package main

// Загрузка данных хакатона на хостинге.
//
// Набор данных (history-data.zip) нельзя класть в GitHub, а секретные файлы
// Render не берут файлы больше 500 КБ. Поэтому на хостинге данные лежат
// в самой базе, в таблице data_files: капитан один раз загружает архив
// на странице /upload.html, сервер кладёт файлы в базу и перезапускается.
// При старте сервер выкладывает файлы из базы во временную папку и читает
// их оттуда, как из обычной папки data.
//
// Загрузка закрыта паролем из переменной ADMIN_TOKEN. Если её нет
// (обычный запуск на своём компьютере), загрузка выключена.

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var dbDataDir = filepath.Join(os.TempDir(), "tarih-data") // сюда выкладываются файлы из базы
var dataName = regexp.MustCompile(`^[a-z0-9_]+\.json$`)

func setupDataFiles(ctx context.Context) error {
	if _, err := db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS data_files (
			name       TEXT PRIMARY KEY,
			content    BYTEA NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return err
	}
	if err := os.MkdirAll(dbDataDir, 0o755); err != nil {
		return err
	}
	rows, err := db.Query(ctx, `SELECT name, content FROM data_files`)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name string
		var content []byte
		if err := rows.Scan(&name, &content); err != nil {
			return err
		}
		if !dataName.MatchString(name) {
			continue
		}
		if err := os.WriteFile(filepath.Join(dbDataDir, name), content, 0o644); err != nil {
			return err
		}
		n++
	}
	if n > 0 {
		log.Printf("данные: %d файлов взято из базы (таблица data_files)", n)
	}
	return rows.Err()
}

// haveEvents — есть ли events.json хоть где-нибудь: в папке data или в базе.
func haveEvents() bool {
	_, err := os.Stat(dataFile("events.json"))
	return err == nil
}

// POST /api/admin/upload — multipart: token и файлы (*.json или history-data.zip).
func adminUpload(w http.ResponseWriter, r *http.Request) {
	want := os.Getenv("ADMIN_TOKEN")
	if want == "" {
		http.Error(w, "Загрузка выключена: на сервере не задан ADMIN_TOKEN.", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "нужен POST", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 100<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		http.Error(w, "Не получилось принять файлы: "+err.Error(), http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("token")), []byte(want)) != 1 {
		http.Error(w, "Неверный пароль (ADMIN_TOKEN).", http.StatusForbidden)
		return
	}

	files := map[string][]byte{}
	for _, fh := range r.MultipartForm.File["files"] {
		f, err := fh.Open()
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			continue
		}
		if strings.HasSuffix(strings.ToLower(fh.Filename), ".zip") {
			zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				http.Error(w, fh.Filename+": это не zip-архив", http.StatusBadRequest)
				return
			}
			for _, zf := range zr.File {
				name := path.Base(zf.Name)
				if zf.FileInfo().IsDir() || strings.HasPrefix(name, ".") || !dataName.MatchString(name) {
					continue
				}
				rc, err := zf.Open()
				if err != nil {
					continue
				}
				b, err := io.ReadAll(io.LimitReader(rc, 50<<20))
				rc.Close()
				if err == nil {
					files[name] = b
				}
			}
			continue
		}
		files[filepath.Base(fh.Filename)] = raw
	}

	saved, skipped := []string{}, []string{}
	for name, b := range files {
		if !dataName.MatchString(name) || !json.Valid(b) {
			skipped = append(skipped, name)
			continue
		}
		if _, err := db.Exec(r.Context(), `
			INSERT INTO data_files (name, content) VALUES ($1, $2)
			ON CONFLICT (name) DO UPDATE SET content = EXCLUDED.content, updated_at = now()`, name, b); err != nil {
			http.Error(w, "база не приняла "+name+": "+err.Error(), http.StatusInternalServerError)
			return
		}
		saved = append(saved, fmt.Sprintf("%s (%d КБ)", name, len(b)/1024))
	}
	if len(saved) == 0 {
		http.Error(w, "Не нашёл ни одного .json. Выбери history-data.zip или файлы из папки data.", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": saved, "skipped": skipped, "restarting": true})
	log.Printf("данные: загружены %v, перезапускаюсь, чтобы прочитать их", saved)
	// Хостинг сам поднимет сервер заново, и он прочитает данные из базы.
	go func() { time.Sleep(time.Second); os.Exit(0) }()
}
