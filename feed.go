// «Лента»: история в формате TikTok для подготовки к ЕНТ.
//
// Бесконечная лента карточек: событие и быстрый вопрос к нему. Чтобы хотелось возвращаться:
//   - комбо: 5 верных подряд дают ×2 очков, 10 подряд дают ×3, ошибка сбрасывает серию;
//   - серия дней 🔥: сколько дней подряд человек занимался;
//   - шкала «100 дат ЕНТ»: сколько главных дат уже выучено;
//   - интервальное повторение: на чём ошибся, то вернётся завтра, выученное — реже (1, 3, 7, 14, 30 дней);
//   - дневная цель: после неё лента честно говорит «на сегодня достаточно».
//
// Как и в батле, правильный ответ хранится только в базе и приходит клиенту после ответа.
package main

import (
	"context"
	"errors"
	"fmt"
	mrand "math/rand"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	dailyGoal = 30 // ответов в день: после них лента предлагает отдохнуть
	// «Сегодня» считаем по времени Казахстана (UTC+5), а не по часам сервера.
	kzToday = `((now() AT TIME ZONE 'UTC') + interval '5 hours')::date`
)

var (
	eventImage = map[string]string{} // id события -> картинка
	ent100     []string              // id событий из «100 главных дат ЕНТ»
)

// flexBool читает true, "true", 1 или "1" как правду.
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	s := strings.ToLower(strings.Trim(string(b), `"`))
	*f = s == "true" || s == "1" || s == "да"
	return nil
}

// multiplier: во сколько раз умножаются очки при текущем комбо.
func multiplier(combo int) int {
	switch {
	case combo >= 10:
		return 3
	case combo >= 5:
		return 2
	}
	return 1
}

// levelOf: уровень растёт всё медленнее. На 1-й уровень нужно 100 очков, дальше каждый на 50 дороже.
func levelOf(xp int) (level, have, need int) {
	level, need = 1, 100
	for xp >= need {
		xp -= need
		level++
		need += 50
	}
	return level, xp, need
}

// через сколько дней повторить карточку: номер «коробки» -> дни
var reviewDays = []int{0, 1, 3, 7, 14, 30}

func createFeedTables(ctx context.Context) error {
	_, err := db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS feed_users (
			token         TEXT PRIMARY KEY,        -- секрет из localStorage телефона
			name          TEXT NOT NULL DEFAULT '',
			xp            INT NOT NULL DEFAULT 0 CHECK (xp >= 0),
			combo         INT NOT NULL DEFAULT 0,  -- верных подряд прямо сейчас
			best_combo    INT NOT NULL DEFAULT 0,
			streak        INT NOT NULL DEFAULT 0,  -- дней подряд
			best_streak   INT NOT NULL DEFAULT 0,
			last_day      DATE,                    -- последний день, когда занимался
			today_answers INT NOT NULL DEFAULT 0,
			answers       INT NOT NULL DEFAULT 0,
			right_answers INT NOT NULL DEFAULT 0,
			created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS feed_cards (
			id          TEXT PRIMARY KEY,
			token       TEXT NOT NULL REFERENCES feed_users(token) ON DELETE CASCADE,
			type        TEXT NOT NULL,
			prompt      TEXT NOT NULL,
			options     TEXT[] NOT NULL,
			correct     INT NOT NULL,              -- уходит клиенту только после ответа
			info        TEXT NOT NULL DEFAULT '',
			event_ids   TEXT[] NOT NULL DEFAULT '{}',
			pick        INT,
			answered_at TIMESTAMPTZ,               -- заполнено = на карточку уже ответили
			created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS feed_cards_token ON feed_cards (token, created_at DESC);
		CREATE TABLE IF NOT EXISTS feed_progress (
			token    TEXT NOT NULL REFERENCES feed_users(token) ON DELETE CASCADE,
			event_id TEXT NOT NULL,
			box      INT NOT NULL DEFAULT 0 CHECK (box BETWEEN 0 AND 5), -- 0 = не знает, 5 = знает твёрдо
			due      DATE NOT NULL,                -- когда показать снова
			right_n  INT NOT NULL DEFAULT 0,
			wrong_n  INT NOT NULL DEFAULT 0,
			PRIMARY KEY (token, event_id)
		);`)
	return err
}

func setupFeed(ctx context.Context) error {
	if err := createFeedTables(ctx); err != nil {
		return err
	}
	for _, e := range byID {
		if e.Year != 0 && e.Title != "" {
			feedPool = append(feedPool, e)
		}
	}
	http.HandleFunc("/api/feed/hello", feedHello)
	http.HandleFunc("/api/feed/next", feedNext)
	http.HandleFunc("/api/feed/answer", feedAnswer)
	return nil
}

var feedPool []Event // события с годом: из них делаются карточки

// ---------- профиль ----------

type Profile struct {
	Name        string `json:"name"`
	XP          int    `json:"xp"`
	Level       int    `json:"level"`
	LevelXP     int    `json:"level_xp"`   // очков набрано внутри уровня
	LevelNeed   int    `json:"level_need"` // сколько нужно на следующий уровень
	Combo       int    `json:"combo"`
	Multiplier  int    `json:"multiplier"`
	BestCombo   int    `json:"best_combo"`
	Streak      int    `json:"streak"`
	BestStreak  int    `json:"best_streak"`
	Today       int    `json:"today"`
	DailyGoal   int    `json:"daily_goal"`
	Ent100      int    `json:"ent100"` // сколько из 100 главных дат выучено
	Ent100Total int    `json:"ent100_total"`
	StreakAlive bool   `json:"streak_alive"` // false: сегодня ещё не занимался, серия под угрозой
	Accuracy    int    `json:"accuracy"`     // процент верных за всё время
}

// loadProfile читает профиль. Серия считается живой, если занимался сегодня или вчера.
func loadProfile(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, token string) (Profile, error) {
	var p Profile
	var answers, right int
	var activeToday, activeYesterday bool
	err := q.QueryRow(ctx, `
		SELECT name, xp, combo, best_combo, streak, best_streak, answers, right_answers,
		       COALESCE(last_day = `+kzToday+`, false),
		       COALESCE(last_day = `+kzToday+` - 1, false),
		       CASE WHEN last_day = `+kzToday+` THEN today_answers ELSE 0 END,
		       (SELECT count(*) FROM feed_progress f
		        WHERE f.token = u.token AND f.box >= 2 AND f.event_id = ANY($2))
		FROM feed_users u WHERE token = $1`, token, ent100).
		Scan(&p.Name, &p.XP, &p.Combo, &p.BestCombo, &p.Streak, &p.BestStreak, &answers, &right,
			&activeToday, &activeYesterday, &p.Today, &p.Ent100)
	if err != nil {
		return p, err
	}
	if !activeToday && !activeYesterday {
		p.Streak = 0 // пропустил день: серия сгорела
	}
	p.StreakAlive = activeToday
	p.Level, p.LevelXP, p.LevelNeed = levelOf(p.XP)
	p.Multiplier = multiplier(p.Combo)
	p.DailyGoal = dailyGoal
	p.Ent100Total = len(ent100)
	if answers > 0 {
		p.Accuracy = 100 * right / answers
	}
	return p, nil
}

// POST /api/feed/hello — вход в ленту. Тело: {token, name}. Нет токена — заводим нового ученика.
func feedHello(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
		Name  string `json:"name"`
	}
	if !readBody(w, r, &in) {
		return
	}
	in.Name = cleanName(in.Name)
	ctx := r.Context()
	tag, err := db.Exec(ctx, `UPDATE feed_users SET name = COALESCE(NULLIF($2, ''), name) WHERE token = $1`, in.Token, in.Name)
	if err != nil {
		dbFail(w, err)
		return
	}
	if in.Token == "" || tag.RowsAffected() == 0 {
		in.Token = secret()
		if _, err := db.Exec(ctx, `INSERT INTO feed_users (token, name) VALUES ($1, $2)`, in.Token, in.Name); err != nil {
			dbFail(w, err)
			return
		}
	}
	p, err := loadProfile(ctx, db, in.Token)
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": in.Token, "profile": p})
}

// ---------- карточки ----------

// orderFor: «Что было раньше?» для события a и пары к нему из той же истории (kz или world).
func orderFor(a Event) (Question, bool) {
	for try := 0; try < 300; try++ {
		b := feedPool[mrand.Intn(len(feedPool))]
		if b.ID == a.ID || b.Subject != a.Subject || abs(a.Year-b.Year) < 20 {
			continue
		}
		options, correct := []string{a.Title, b.Title}, 0
		if b.Year < a.Year {
			correct = 1
		}
		if mrand.Intn(2) == 0 { // правильный не всегда сверху
			options[0], options[1] = options[1], options[0]
			correct = 1 - correct
		}
		return Question{
			Type:    "order",
			Prompt:  "Что было раньше?",
			Options: options,
			Correct: correct,
			Info:    sentence(a.Title+": "+a.DateLabel) + " " + sentence(b.Title+": "+b.DateLabel),
		}, true
	}
	return Question{}, false
}

// chooseEvent решает, о чём будет следующая карточка:
//  1. то, что пора повторить (ошибся раньше или срок подошёл);
//  2. дата из «100 главных», которую ещё не выучил;
//  3. любое событие — чтобы было разнообразно.
//
// События последних карточек не повторяем, чтобы не было одного и того же подряд.
func chooseEvent(ctx context.Context, token string) (Event, error) {
	recent := map[string]bool{}
	rows, err := db.Query(ctx, `
		SELECT unnest(event_ids) FROM (
			SELECT event_ids FROM feed_cards WHERE token = $1 ORDER BY created_at DESC LIMIT 8
		) last`, token)
	if err != nil {
		return Event{}, err
	}
	for rows.Next() {
		var id string
		rows.Scan(&id)
		recent[id] = true
	}
	rows.Close()

	pickFrom := func(ids []string) (Event, bool) {
		for _, i := range mrand.Perm(len(ids)) {
			if e, ok := byID[ids[i]]; ok && !recent[e.ID] && e.Year != 0 {
				return e, true
			}
		}
		return Event{}, false
	}

	roll := mrand.Intn(100)
	if roll < 45 { // повторение
		due := []string{}
		rows, err := db.Query(ctx, `
			SELECT event_id FROM feed_progress
			WHERE token = $1 AND due <= `+kzToday+` ORDER BY box, due LIMIT 10`, token)
		if err != nil {
			return Event{}, err
		}
		for rows.Next() {
			var id string
			rows.Scan(&id)
			due = append(due, id)
		}
		rows.Close()
		if e, ok := pickFrom(due); ok {
			return e, nil
		}
	}
	if roll < 85 && len(ent100) > 0 { // новые даты из «100 главных»
		fresh := []string{}
		rows, err := db.Query(ctx, `
			SELECT id FROM unnest($2::text[]) id
			WHERE NOT EXISTS (SELECT 1 FROM feed_progress f WHERE f.token = $1 AND f.event_id = id AND f.box >= 2)`,
			token, ent100)
		if err != nil {
			return Event{}, err
		}
		for rows.Next() {
			var id string
			rows.Scan(&id)
			fresh = append(fresh, id)
		}
		rows.Close()
		if e, ok := pickFrom(fresh); ok {
			return e, nil
		}
	}
	for try := 0; try < 50; try++ {
		e := feedPool[mrand.Intn(len(feedPool))]
		if !recent[e.ID] {
			return e, nil
		}
	}
	return feedPool[mrand.Intn(len(feedPool))], nil
}

// GET /api/feed/next?token=... — следующая карточка ленты, без правильного ответа.
func feedNext(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "карточку берут методом GET", http.StatusMethodNotAllowed) // 405
		return
	}
	if len(feedPool) < 2 {
		http.Error(w, "нет событий: проверь папку data", http.StatusInternalServerError)
		return
	}
	ctx := r.Context()
	token := r.URL.Query().Get("token")
	var exists bool
	db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM feed_users WHERE token = $1)`, token).Scan(&exists)
	if !exists {
		http.Error(w, "сначала войди: POST /api/feed/hello", http.StatusForbidden) // 403
		return
	}

	e, err := chooseEvent(ctx, token)
	if err != nil {
		dbFail(w, err)
		return
	}
	// Тип карточки выбираем случайно, но только из тех, что подходят к событию.
	// Доли: правитель 10%, деятель 10%, «что раньше» 20%, год 25%, место 15%, остальное — век.
	var q Question
	ok := false
	switch n := mrand.Intn(100); {
	case n < 10:
		q, ok = rulerQ(map[string]bool{})
	case n < 20:
		q, ok = personQ(map[string]bool{})
	case n < 40:
		q, ok = orderFor(e)
	case n < 65 && yearOK(e):
		q, ok = yearFor(e), true
	case n < 80 && placeOK(e):
		q, ok = placeFor(e)
	}
	if !ok && yearHidden(e) {
		q, ok = centuryFor(e), true
	}
	if !ok { // год написан в названии: век спрашивать бессмысленно, спросим «что раньше»
		q, ok = orderFor(e)
	}
	if !ok {
		q = centuryFor(e)
	}
	events := []string{e.ID}
	if q.Type == "ruler" || q.Type == "person" {
		events = []string{} // правители и деятели не входят в прогресс дат
	}

	id := secret()
	if _, err := db.Exec(ctx, `
		INSERT INTO feed_cards (id, token, type, prompt, options, correct, info, event_ids)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		id, token, q.Type, q.Prompt, q.Options, q.Correct, q.Info, events); err != nil {
		dbFail(w, err)
		return
	}
	card := map[string]any{"id": id, "type": q.Type, "text": q.Prompt, "options": q.Options}
	if q.Type != "ruler" && q.Type != "person" {
		card["title"] = e.Title
		card["image"] = eventImage[e.ID]
		card["ent100"] = contains(ent100, e.ID)
	}
	writeJSON(w, http.StatusOK, card)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// POST /api/feed/answer — ответ на карточку. Тело: {token, card, pick}.
// Всё в одной транзакции: карточка закрывается, комбо, очки, серия дней и прогресс по датам.
func feedAnswer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
		Card  string `json:"card"`
		Pick  int    `json:"pick"`
	}
	if !readBody(w, r, &in) {
		return
	}
	ctx := r.Context()
	if in.Pick < 0 || in.Pick > 3 {
		http.Error(w, "pick: номер варианта от 0 до 3", http.StatusBadRequest) // 400
		return
	}
	if !knownUser(ctx, w, in.Token) { // без токена или с чужим: 403, как в /api/feed/next
		return
	}
	var res map[string]any
	errAnswered := errors.New("answered")

	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// 1. Закрыть карточку. Второй ответ на ту же карточку сюда не пройдёт.
		var correctPick int
		var info, typ string
		var events []string
		err := tx.QueryRow(ctx, `
			UPDATE feed_cards SET pick = $3, answered_at = now()
			WHERE id = $1 AND token = $2 AND answered_at IS NULL
			  AND $3 < cardinality(options)            -- в «Что было раньше?» всего 2 варианта
			RETURNING correct, info, type, event_ids`, in.Card, in.Token, in.Pick).
			Scan(&correctPick, &info, &typ, &events)
		if errors.Is(err, pgx.ErrNoRows) {
			return errAnswered
		}
		if err != nil {
			return err
		}
		right := in.Pick == correctPick

		// 2. Ученик: блокируем строку (FOR UPDATE), чтобы два быстрых ответа не перепутали комбо.
		var combo, streak, todayN int
		var lastDay *time.Time
		var today time.Time
		if err := tx.QueryRow(ctx, `
			SELECT combo, streak, today_answers, last_day, `+kzToday+`
			FROM feed_users WHERE token = $1 FOR UPDATE`, in.Token).
			Scan(&combo, &streak, &todayN, &lastDay, &today); err != nil {
			return err
		}

		// Серия дней: сегодня уже был — не меняется; вчера был — +1; иначе начинаем заново.
		streakUp := false
		switch {
		case lastDay != nil && lastDay.Equal(today):
			todayN++
		case lastDay != nil && lastDay.AddDate(0, 0, 1).Equal(today):
			streak, todayN, streakUp = streak+1, 1, true
		default:
			streak, todayN, streakUp = 1, 1, true
		}

		points := 0
		if right {
			combo++
			points = 10 * multiplier(combo)
		} else {
			combo = 0
		}
		rightInc := 0
		if right {
			rightInc = 1
		}
		if _, err := tx.Exec(ctx, `
			UPDATE feed_users SET
				xp = xp + $2, combo = $3, best_combo = GREATEST(best_combo, $3),
				streak = $4, best_streak = GREATEST(best_streak, $4),
				last_day = $5, today_answers = $6,
				answers = answers + 1, right_answers = right_answers + $7
			WHERE token = $1`, in.Token, points, combo, streak, today, todayN, rightInc); err != nil {
			return err
		}

		// 3. Интервальное повторение: верно — карточка уходит в следующую «коробку» и вернётся позже;
		//    ошибка — назад в первую коробку, покажем снова сегодня же.
		for _, id := range events {
			if _, err := tx.Exec(ctx, `
				INSERT INTO feed_progress (token, event_id, box, due, right_n, wrong_n)
				VALUES ($1, $2, CASE WHEN $3 THEN 1 ELSE 0 END,
				        `+kzToday+` + CASE WHEN $3 THEN ($4::int[])[2] ELSE 0 END,
				        CASE WHEN $3 THEN 1 ELSE 0 END, CASE WHEN $3 THEN 0 ELSE 1 END)
				ON CONFLICT (token, event_id) DO UPDATE SET
					box = CASE WHEN $3 THEN LEAST(feed_progress.box + 1, 5) ELSE 0 END,
					due = `+kzToday+` + CASE WHEN $3 THEN ($4::int[])[LEAST(feed_progress.box + 1, 5) + 1] ELSE 0 END,
					right_n = feed_progress.right_n + CASE WHEN $3 THEN 1 ELSE 0 END,
					wrong_n = feed_progress.wrong_n + CASE WHEN $3 THEN 0 ELSE 1 END`,
				in.Token, id, right, reviewDays); err != nil {
				return err
			}
		}

		p, err := loadProfile(ctx, tx, in.Token)
		if err != nil {
			return err
		}

		// Поводы для праздника на экране.
		milestone := ""
		switch {
		case right && combo == 5:
			milestone = "Комбо ×2! 5 верных подряд"
		case right && combo == 10:
			milestone = "Комбо ×3! 10 верных подряд"
		case right && combo > 10 && combo%10 == 0:
			milestone = fmt.Sprintf("%d подряд без ошибок!", combo)
		case streakUp && streak > 1:
			milestone = fmt.Sprintf("🔥 %d дней подряд!", streak)
		case todayN == dailyGoal:
			milestone = "Дневная цель выполнена! На сегодня можно отдохнуть"
		}
		res = map[string]any{
			"correct":    right,
			"right_pick": correctPick,
			"info":       info,
			"points":     points,
			"streak_up":  streakUp,
			"goal_done":  todayN >= dailyGoal,
			"milestone":  milestone,
			"profile":    p,
		}
		return nil
	})
	if errors.Is(err, errAnswered) {
		http.Error(w, "на эту карточку уже ответили, её нет или такого варианта нет", http.StatusConflict) // 409
		return
	}
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
