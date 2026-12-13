// «База вживую»: страница /db.html показывает, что лежит в PostgreSQL прямо сейчас.
// Её открывают на защите, когда жюри спрашивает «а где это хранится?».
//
// Только чтение. Секреты сюда не попадают:
//   - токены игроков и секрет ведущего не выбираются вовсе;
//   - правильный ответ открытого вопроса и тексты следующих вопросов скрыты,
//     иначе по этой странице можно было бы подсмотреть ответ во время игры;
//   - у карточек ленты правильный ответ виден только после ответа.
package main

import (
	"fmt"
	"net/http"
	"time"
)

// dbSection — одна таблица на странице: что в ней хранится и последние строки.
type dbSection struct {
	Table string     `json:"table"`
	About string     `json:"about"`
	Count int        `json:"count"`
	Cols  []string   `json:"cols"`
	Rows  [][]string `json:"rows"`
}

var dbSections = []struct {
	table, about, sql string
}{
	{"rooms", "комнаты батла: код, фаза игры, номер вопроса. Секрет ведущего здесь не показан", `
		SELECT code AS "комната", phase AS "фаза", q_num || ' из ' || total_q AS "вопрос",
		       to_char(q_started_at, 'HH24:MI:SS') AS "вопрос открыт в", to_char(created_at, 'HH24:MI:SS') AS "создана"
		FROM rooms ORDER BY created_at DESC LIMIT 8`},
	{"room_players", "игроки комнат и их очки. Токен игрока здесь не показан", `
		SELECT p.room AS "комната", p.name AS "игрок",
		       -- пока вопрос открыт, показываем очки до него: иначе рост очков + «выбрал» выдают ответ
		       p.score - COALESCE((SELECT a.points FROM room_answers a
		                           WHERE a.room = p.room AND a.player = p.name AND a.n = r.q_num AND r.phase = 'question'), 0) AS "очки",
		       p.joined_q AS "играет с вопроса", to_char(p.joined_at, 'HH24:MI:SS') AS "вошёл"
		FROM room_players p JOIN rooms r ON r.code = p.room
		ORDER BY p.joined_at DESC LIMIT 10`},
	{"room_questions", "вопросы комнат. Правильный ответ живёт только здесь и скрыт, пока вопрос открыт", `
		SELECT q.room AS "комната", q.n AS "№", q.type AS "тип",
		       CASE WHEN r.phase <> 'end' AND q.n > r.q_num THEN '🔒 следующий вопрос' ELSE q.prompt END AS "вопрос",
		       CASE WHEN r.phase <> 'end' AND (q.n > r.q_num OR (q.n = r.q_num AND r.phase = 'question'))
		            THEN '🔒 скрыт, пока вопрос открыт' ELSE q.options[q.correct + 1] END AS "правильный ответ",
		       array_to_string(q.topics, ', ') AS "темы ЕНТ"
		FROM room_questions q JOIN rooms r ON r.code = q.room
		ORDER BY r.created_at DESC, q.n LIMIT 12`},
	// Пока вопрос открыт, «верно» и «очки» скрыты: в «Что было раньше?» два варианта,
	// и по чужому «✘» сразу ясно, какой ответ правильный.
	{"room_answers", "ответы в батле: что выбрал, верно ли, сколько очков и за сколько миллисекунд", `
		SELECT a.room AS "комната", a.n AS "№", a.player AS "игрок", a.pick AS "выбрал",
		       CASE WHEN r.phase = 'question' AND a.n = r.q_num THEN '🔒 после вопроса'
		            WHEN a.correct THEN '✔' ELSE '✘' END AS "верно",
		       CASE WHEN r.phase = 'question' AND a.n = r.q_num THEN '🔒' ELSE a.points::text END AS "очки",
		       a.ms AS "мс", to_char(a.created_at, 'HH24:MI:SS') AS "когда"
		FROM room_answers a JOIN rooms r ON r.code = a.room
		ORDER BY a.created_at DESC LIMIT 12`},
	{"feed_users", "ученики ленты: очки, комбо, серия дней. Токен здесь не показан", `
		SELECT name AS "ученик", xp AS "очки", combo AS "комбо", best_combo AS "лучшее комбо",
		       streak AS "дней подряд", answers AS "ответов", right_answers AS "верных"
		FROM feed_users ORDER BY created_at DESC LIMIT 8`},
	{"feed_cards", "выданные карточки ленты. Правильный ответ виден только после ответа", `
		SELECT f.name AS "ученик", c.type AS "тип", c.prompt AS "вопрос",
		       CASE WHEN c.answered_at IS NULL THEN '🔒 ещё не ответил' ELSE c.options[c.correct + 1] END AS "правильный ответ",
		       COALESCE(c.options[c.pick + 1], '') AS "ответ ученика",
		       COALESCE(to_char(c.answered_at, 'HH24:MI:SS'), '') AS "ответил в"
		FROM feed_cards c JOIN feed_users f ON f.token = c.token
		ORDER BY c.created_at DESC LIMIT 10`},
	{"feed_progress", "интервальное повторение: когда показать событие снова", `
		SELECT f.name AS "ученик", p.event_id AS "событие", p.box AS "коробка", to_char(p.due, 'YYYY-MM-DD') AS "повторить",
		       p.right_n AS "верно", p.wrong_n AS "ошибок"
		FROM feed_progress p JOIN feed_users f ON f.token = p.token
		ORDER BY p.due, p.event_id LIMIT 10`},
	{"daily_games", "«Дата дня»: одна строка на человека в день, все попытки по порядку", `
		SELECT f.name AS "ученик", to_char(d.day, 'YYYY-MM-DD') AS "день", array_to_string(d.guesses, ', ') AS "попытки",
		       d.solved AS "угадал", d.finished AS "закончил"
		FROM daily_games d JOIN feed_users f ON f.token = d.token
		ORDER BY d.day DESC LIMIT 8`},
	{"players", "игроки мини-игр стартера («Что было раньше?», «Угадай где»)", `
		SELECT name AS "игрок", points AS "очки", answers AS "ответов" FROM players ORDER BY points DESC LIMIT 8`},
	{"answers", "журнал ответов мини-игр стартера", `
		SELECT player AS "игрок", game AS "игра", correct AS "верно", points AS "очки",
		       to_char(created_at, 'HH24:MI:SS') AS "когда"
		FROM answers ORDER BY id DESC LIMIT 8`},
}

// dbChecks — проверки целостности: их результат должен быть 0.
var dbChecks = []struct {
	name, sql string
}{
	{"игроков, у которых очки ≠ сумма очков за их ответы", `
		SELECT count(*) FROM room_players p
		WHERE p.score <> (SELECT COALESCE(sum(a.points), 0) FROM room_answers a WHERE a.room = p.room AND a.player = p.name)`},
	{"двойных ответов на один вопрос в батле", `
		SELECT count(*) FROM (SELECT 1 FROM room_answers GROUP BY room, n, player HAVING count(*) > 1) d`},
	{"ответов после конца таймера (15 с + 1 с запаса)", `
		SELECT count(*) FROM room_answers WHERE ms > 16000`},
	{"строк с отрицательными очками", `
		SELECT (SELECT count(*) FROM room_players WHERE score < 0) + (SELECT count(*) FROM feed_users WHERE xp < 0)`},
}

func cell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		if x {
			return "✔"
		}
		return "✘"
	case time.Time:
		return x.Format("15:04:05")
	}
	return fmt.Sprint(v)
}

// GET /api/db/view — содержимое базы для страницы /db.html
func dbView(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "методом GET", http.StatusMethodNotAllowed) // 405
		return
	}
	ctx := r.Context()
	sections := []dbSection{}
	for _, s := range dbSections {
		sec := dbSection{Table: s.table, About: s.about, Rows: [][]string{}}
		// Имя таблицы взято из списка выше, а не из запроса, поэтому подставлять его в SQL безопасно.
		if err := db.QueryRow(ctx, `SELECT count(*) FROM `+s.table).Scan(&sec.Count); err != nil {
			dbFail(w, err)
			return
		}
		rows, err := db.Query(ctx, s.sql)
		if err != nil {
			dbFail(w, err)
			return
		}
		for _, f := range rows.FieldDescriptions() {
			sec.Cols = append(sec.Cols, f.Name)
		}
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				rows.Close()
				dbFail(w, err)
				return
			}
			row := make([]string, len(vals))
			for i, v := range vals {
				row[i] = cell(v)
			}
			sec.Rows = append(sec.Rows, row)
		}
		rows.Close()
		sections = append(sections, sec)
	}

	type check struct {
		Name  string `json:"name"`
		Value int    `json:"value"`
	}
	checks := []check{}
	for _, c := range dbChecks {
		var n int
		if err := db.QueryRow(ctx, c.sql).Scan(&n); err != nil {
			dbFail(w, err)
			return
		}
		checks = append(checks, check{c.name, n})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"time":     time.Now().Format("15:04:05"),
		"sections": sections,
		"checks":   checks,
	})
}
