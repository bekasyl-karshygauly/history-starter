// «Дата дня»: одно событие в день, одинаковое для всех. Угадай год за 6 попыток.
//
// После каждой попытки сервер говорит «раньше» или «позже» и насколько близко.
// Результат делится эмодзи, как в Wordle: друзья видят его в Telegram или Instagram и приходят сами.
// Загаданный год хранится только на сервере и уходит клиенту, когда игра закончена.
package main

import (
	"context"
	"errors"
	"hash/fnv"
	"net/http"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

const dailyTries = 6

// с этого дня считаются номера: «Дата дня #1»
var dailyEpoch = time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)

var dailyPool []Event // события Казахстана с точным годом нашей эры

func createDailyTables(ctx context.Context) error {
	_, err := db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS daily_games (
			token    TEXT NOT NULL REFERENCES feed_users(token) ON DELETE CASCADE,
			day      DATE NOT NULL,
			event_id TEXT NOT NULL,
			guesses  INT[] NOT NULL DEFAULT '{}',   -- годы, которые человек назвал, по порядку
			solved   BOOLEAN NOT NULL DEFAULT false,
			finished BOOLEAN NOT NULL DEFAULT false,
			PRIMARY KEY (token, day)                -- одна игра на человека в день
		);`)
	return err
}

func setupDaily(ctx context.Context) error {
	if err := createDailyTables(ctx); err != nil {
		return err
	}
	// Сначала «100 главных дат ЕНТ»; если их нет, все события Казахстана с точным годом.
	for _, e := range dated {
		if e.Year > 0 && contains(ent100, e.ID) {
			dailyPool = append(dailyPool, e)
		}
	}
	if len(dailyPool) < 30 {
		dailyPool = nil
		for _, e := range dated {
			if e.Year > 0 {
				dailyPool = append(dailyPool, e)
			}
		}
	}
	// Порядок по id: у всех серверов с одним набором данных «дата дня» одинаковая.
	sort.Slice(dailyPool, func(i, j int) bool { return dailyPool[i].ID < dailyPool[j].ID })
	http.HandleFunc("/api/daily", dailyState)
	http.HandleFunc("/api/daily/guess", dailyGuess)
	return nil
}

// kzDay: сегодняшняя дата по времени Казахстана (UTC+5).
func kzDay() time.Time {
	t := time.Now().UTC().Add(5 * time.Hour)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// eventOfDay выбирает событие дня: хеш от даты, поэтому оно не меняется в течение дня
// и одинаковое у всех игроков, но заранее его не угадать.
func eventOfDay(day time.Time) Event {
	h := fnv.New32a()
	h.Write([]byte("tarikh-daily:" + day.Format("2006-01-02")))
	return dailyPool[int(h.Sum32()%uint32(len(dailyPool)))]
}

// Hint — подсказка к одной попытке.
type Hint struct {
	Year int    `json:"year"`
	Dir  string `json:"dir"`  // up: загаданный год позже; down: раньше; ok: угадал
	Heat string `json:"heat"` // ok, hot (до 10 лет), warm (до 50), cold (дальше)
}

func hintFor(guess, answer int) Hint {
	h := Hint{Year: guess, Dir: "ok", Heat: "ok"}
	if guess < answer {
		h.Dir = "up"
	} else if guess > answer {
		h.Dir = "down"
	}
	switch d := abs(guess - answer); {
	case d == 0:
	case d <= 10:
		h.Heat = "hot"
	case d <= 50:
		h.Heat = "warm"
	default:
		h.Heat = "cold"
	}
	return h
}

// dailyStats: сколько раз играл, сколько угадал и сколько дней подряд угадывает.
func dailyStats(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, token string, today time.Time) (map[string]int, error) {
	rows, err := q.Query(ctx, `SELECT day, solved FROM daily_games WHERE token = $1 AND finished ORDER BY day DESC`, token)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	played, won, streak := 0, 0, 0
	expect := today // серия считается от сегодня, а если сегодня ещё не играл — от вчера
	counting := true
	for rows.Next() {
		var day time.Time
		var solved bool
		rows.Scan(&day, &solved)
		played++
		if solved {
			won++
		}
		if !counting {
			continue
		}
		if played == 1 && day.Before(today) {
			expect = today.AddDate(0, 0, -1)
		}
		if solved && day.Equal(expect) {
			streak++
			expect = expect.AddDate(0, 0, -1)
		} else {
			counting = false
		}
	}
	return map[string]int{"played": played, "won": won, "streak": streak}, nil
}

// view собирает ответ клиенту. Год и описание события — только когда игра закончена.
func dailyView(ctx context.Context, token string, day time.Time, e Event, guesses []int, solved, finished bool) (map[string]any, error) {
	hints := []Hint{}
	for _, g := range guesses {
		hints = append(hints, hintFor(g, e.Year))
	}
	out := map[string]any{
		"number":   int(day.Sub(dailyEpoch).Hours()/24) + 1,
		"day":      day.Format("2006-01-02"),
		"title":    e.Title,
		"place":    e.Place,
		"image":    eventImage[e.ID],
		"tries":    dailyTries,
		"guesses":  hints,
		"solved":   solved,
		"finished": finished,
	}
	if finished {
		out["answer"] = map[string]any{"year": e.Year, "date": e.DateLabel, "text": e.Text}
	}
	stats, err := dailyStats(ctx, db, token, day)
	if err != nil {
		return nil, err
	}
	out["stats"] = stats
	return out, nil
}

func knownUser(ctx context.Context, w http.ResponseWriter, token string) bool {
	var ok bool
	db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM feed_users WHERE token = $1)`, token).Scan(&ok)
	if !ok {
		http.Error(w, "сначала войди: POST /api/feed/hello", http.StatusForbidden) // 403
	}
	return ok
}

// GET /api/daily?token=… — сегодняшняя загадка и мои попытки.
func dailyState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "загадку берут методом GET", http.StatusMethodNotAllowed) // 405
		return
	}
	if len(dailyPool) == 0 {
		http.Error(w, "нет событий для даты дня: проверь папку data", http.StatusInternalServerError)
		return
	}
	ctx := r.Context()
	token := r.URL.Query().Get("token")
	if !knownUser(ctx, w, token) {
		return
	}
	day := kzDay()
	e := eventOfDay(day)
	guesses := []int{}
	var solved, finished bool
	err := db.QueryRow(ctx, `SELECT guesses, solved, finished FROM daily_games WHERE token = $1 AND day = $2`,
		token, day).Scan(&guesses, &solved, &finished)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		dbFail(w, err)
		return
	}
	out, err := dailyView(ctx, token, day, e, guesses, solved, finished)
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/daily/guess — попытка. Тело: {token, year}.
func dailyGuess(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
		Year  int    `json:"year"`
	}
	if !readBody(w, r, &in) {
		return
	}
	ctx := r.Context()
	if len(dailyPool) == 0 {
		http.Error(w, "нет событий для даты дня: проверь папку data", http.StatusInternalServerError)
		return
	}
	if in.Year < 1 || in.Year > 2030 {
		http.Error(w, "год должен быть от 1 до 2030", http.StatusBadRequest) // 400
		return
	}
	if !knownUser(ctx, w, in.Token) {
		return
	}
	day := kzDay()
	e := eventOfDay(day)

	var guesses []int
	var solved, finished bool
	errDone := errors.New("done")
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// Строка игры создаётся при первой попытке; FOR UPDATE: две быстрые попытки встанут в очередь.
		if _, err := tx.Exec(ctx, `INSERT INTO daily_games (token, day, event_id) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, in.Token, day, e.ID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT guesses, finished FROM daily_games WHERE token = $1 AND day = $2 FOR UPDATE`,
			in.Token, day).Scan(&guesses, &finished); err != nil {
			return err
		}
		if finished {
			return errDone
		}
		guesses = append(guesses, in.Year)
		solved = in.Year == e.Year
		finished = solved || len(guesses) >= dailyTries
		if _, err := tx.Exec(ctx, `UPDATE daily_games SET guesses = $3, solved = $4, finished = $5
			WHERE token = $1 AND day = $2`, in.Token, day, guesses, solved, finished); err != nil {
			return err
		}
		if solved { // награда в ленту: чем быстрее угадал, тем больше очков
			_, err := tx.Exec(ctx, `UPDATE feed_users SET xp = xp + $2 WHERE token = $1`,
				in.Token, (dailyTries-len(guesses)+1)*20)
			return err
		}
		return nil
	})
	if errors.Is(err, errDone) {
		http.Error(w, "на сегодня игра уже закончена, приходи завтра", http.StatusConflict) // 409
		return
	}
	if err != nil {
		dbFail(w, err)
		return
	}
	out, err := dailyView(ctx, in.Token, day, e, guesses, solved, finished)
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
