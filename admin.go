package main

// Админка сайта: /admin.html.
//
// Вход по логину и паролю из переменных окружения:
//   ADMIN_LOGIN    — логин (если не задан, то "admin");
//   ADMIN_PASSWORD — пароль (если не задан, берётся ADMIN_TOKEN).
// Если пароля нет совсем, админка выключена.
//
// После входа браузер получает токен на 12 часов: срок и подпись HMAC
// от пароля. Сервер ничего не хранит в памяти, поэтому токен переживает
// перезапуск, а смена пароля сразу выкидывает всех из админки.

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func adminCreds() (login, pass string) {
	// пробелы по краям — частая ошибка при копировании в настройки хостинга
	login = strings.TrimSpace(os.Getenv("ADMIN_LOGIN"))
	if login == "" {
		login = "admin"
	}
	pass = strings.TrimSpace(os.Getenv("ADMIN_PASSWORD"))
	if pass == "" {
		pass = strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	}
	return
}

func adminSign(exp int64, pass string) string {
	m := hmac.New(sha256.New, []byte(pass))
	m.Write([]byte("tarih-admin:" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

// adminOK проверяет заголовок X-Admin-Token. При ошибке сам отвечает 401.
func adminOK(w http.ResponseWriter, r *http.Request) bool {
	_, pass := adminCreds()
	tok := r.Header.Get("X-Admin-Token")
	expS, sig, ok := strings.Cut(tok, ".")
	exp, err := strconv.ParseInt(expS, 10, 64)
	if pass == "" || !ok || err != nil || time.Now().Unix() > exp ||
		!hmac.Equal([]byte(sig), []byte(adminSign(exp, pass))) {
		http.Error(w, "нужно войти в админку", http.StatusUnauthorized)
		return false
	}
	return true
}

// POST /api/admin/login {"login":"admin","password":"…"} → {"token":"…"}
func adminLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ Login, Password string }
	if !readBody(w, r, &in) {
		return
	}
	login, pass := adminCreds()
	if pass == "" {
		http.Error(w, "админка выключена: на сервере не задан ADMIN_PASSWORD", http.StatusForbidden)
		return
	}
	okL := subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(in.Login))), []byte(strings.ToLower(login))) == 1
	okP := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(in.Password)), []byte(pass)) == 1
	if !okL || !okP {
		time.Sleep(700 * time.Millisecond) // перебор паролей становится долгим
		http.Error(w, "неверный логин или пароль", http.StatusUnauthorized)
		return
	}
	exp := time.Now().Add(12 * time.Hour).Unix()
	writeJSON(w, http.StatusOK, map[string]string{"token": strconv.FormatInt(exp, 10) + "." + adminSign(exp, pass)})
}

// GET /api/admin/overview — всё, что нужно админке, одним ответом.
func adminOverview(w http.ResponseWriter, r *http.Request) {
	if !adminOK(w, r) {
		return
	}
	ctx := r.Context()
	type row = map[string]any
	query := func(sql string, cols ...string) ([]row, error) {
		rows, err := db.Query(ctx, sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []row{}
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				return nil, err
			}
			m := row{}
			for i, c := range cols {
				if t, ok := vals[i].(time.Time); ok {
					vals[i] = t.In(time.FixedZone("KZ", 5*3600)).Format("02.01 15:04")
				}
				m[c] = vals[i]
			}
			out = append(out, m)
		}
		return out, rows.Err()
	}
	res := map[string]any{}
	parts := []struct {
		key, sql string
		cols     []string
	}{
		{"rooms", `SELECT r.code, r.phase, r.q_num, r.total_q, count(p.name), r.created_at
			FROM rooms r LEFT JOIN room_players p ON p.room = r.code
			GROUP BY r.code ORDER BY r.created_at DESC LIMIT 50`,
			[]string{"code", "phase", "q_num", "total_q", "players", "created"}},
		{"room_players", `SELECT p.room, p.name, p.score, p.joined_at
			FROM room_players p JOIN rooms r ON r.code = p.room
			ORDER BY r.created_at DESC, p.score DESC LIMIT 300`,
			[]string{"room", "name", "score", "joined"}},
		{"leaders", `SELECT name, points, answers FROM players ORDER BY points DESC LIMIT 100`,
			[]string{"name", "points", "answers"}},
		{"feed_users", `SELECT token, name, xp, streak, answers, created_at FROM feed_users
			ORDER BY xp DESC LIMIT 100`,
			[]string{"id", "name", "xp", "streak", "answers", "created"}},
	}
	for _, p := range parts {
		v, err := query(p.sql, p.cols...)
		if err != nil {
			dbFail(w, err)
			return
		}
		res[p.key] = v
	}
	writeJSON(w, http.StatusOK, res)
}

// POST /api/admin/action {"action":"…","room":"…","name":"…","id":"…"}
func adminAction(w http.ResponseWriter, r *http.Request) {
	if !adminOK(w, r) {
		return
	}
	var in struct{ Action, Room, Name, ID string }
	if !readBody(w, r, &in) {
		return
	}
	ctx := r.Context()
	var sql string
	var args []any
	switch in.Action {
	case "close_room": // игра сразу заканчивается, игроки видят итог
		sql, args = `UPDATE rooms SET phase = 'end' WHERE code = $1`, []any{in.Room}
	case "delete_room": // вопросы, игроки и ответы удалятся каскадом
		sql, args = `DELETE FROM rooms WHERE code = $1`, []any{in.Room}
	case "kick_player": // ответы игрока удалятся каскадом
		sql, args = `DELETE FROM room_players WHERE room = $1 AND name = $2`, []any{in.Room, in.Name}
	case "delete_leader":
		sql, args = `WITH a AS (DELETE FROM answers WHERE player = $1) DELETE FROM players WHERE name = $1`, []any{in.Name}
	case "reset_leaders":
		sql = `TRUNCATE players, answers`
	case "delete_feed_user": // прогресс, карточки и Дата дня удалятся каскадом
		sql, args = `DELETE FROM feed_users WHERE token = $1`, []any{in.ID}
	default:
		http.Error(w, "неизвестное действие", http.StatusBadRequest)
		return
	}
	tag, err := db.Exec(ctx, sql, args...)
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rows": tag.RowsAffected()})
}
