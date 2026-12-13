// Проверка, что одновременные и повторные запросы не ломают очки.
//
// Запуск при работающем сервере:   go run ./scripts/concurrency
// Другой адрес:                    go run ./scripts/concurrency http://localhost:8090
//
// Три проверки, у каждой сто запросов одновременно:
//  1. Батл: 100 игроков, каждый отправляет ответ дважды в один момент.
//     Принят должен быть ровно один ответ на игрока: 100 принятых и 100 отклонённых.
//  2. Лента: 100 одинаковых ответов на одну карточку. Принят должен быть один.
//  3. Таблица лидеров: 100 верных ответов одного игрока одновременно.
//     Очки должны вырасти ровно на 100×10 без потерянных начислений.
//
// Защита устроена в самой базе (первичные ключи и одна SQL-команда на начисление),
// а не в коде сервера, поэтому она работает при любой нагрузке и после перезапуска.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const n = 100

var base = "http://localhost:8080"
var client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 4 * n}}
var failed bool

type object = map[string]any

func call(method, path string, body any) (int, object) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println("  запрос не удался:", err)
		os.Exit(2)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := object{}
	json.Unmarshal(raw, &out)
	if len(out) == 0 {
		out["text"] = strings.TrimSpace(string(raw))
	}
	return resp.StatusCode, out
}

func check(ok bool, format string, a ...any) {
	mark := "  ✓ "
	if !ok {
		mark, failed = "  ✗ ", true
	}
	fmt.Printf(mark+format+"\n", a...)
}

// parallel запускает f(0..count-1) одновременно и ждёт всех.
func parallel(count int, f func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start // все ждут сигнала и стартуют в один момент
			f(i)
		}(i)
	}
	close(start)
	wg.Wait()
}

func num(v any) int { f, _ := v.(float64); return int(f) }

func main() {
	if len(os.Args) > 1 {
		base = strings.TrimRight(os.Args[1], "/")
	}
	fmt.Printf("Сервер: %s, одновременных запросов: %d\n", base, n)
	if code, _ := call("GET", "/api/leaderboard", nil); code != 200 {
		fmt.Println("Сервер не отвечает. Запусти его: go run .")
		os.Exit(2)
	}

	// ---------- 1. батл ----------
	fmt.Println("\n1. Тарих Батл: каждый из 100 игроков отвечает дважды одновременно")
	_, room := call("POST", "/api/room/create", object{"questions": 3})
	code, hostKey := room["room"].(string), room["host_key"].(string)
	suffix := fmt.Sprint(time.Now().UnixNano() % 100000)
	tokens := make([]string, n)
	for i := 0; i < n; i++ {
		_, j := call("POST", "/api/room/join", object{"room": code, "player": fmt.Sprintf("p%d-%s", i, suffix)})
		tokens[i], _ = j["token"].(string)
	}
	call("POST", "/api/room/start", object{"room": code, "host_key": hostKey})
	// Игроки расходятся по всем вариантам ответа (игрок i выбирает вариант i % вариантов),
	// чтобы кто-то точно ответил верно и сравнивались настоящие очки, а не нули.
	_, q1 := call("GET", "/api/room/state?room="+code, nil)
	qq, _ := q1["question"].(object)
	opts, _ := qq["options"].([]any)
	if len(opts) == 0 {
		opts = []any{nil}
	}
	var mu sync.Mutex
	ok, rejected := 0, 0
	parallel(2*n, func(i int) {
		st, _ := call("POST", "/api/room/answer", object{"room": code, "token": tokens[i%n], "n": 1, "pick": (i % n) % len(opts)})
		mu.Lock()
		defer mu.Unlock()
		if st == 200 {
			ok++
		} else if st == 409 {
			rejected++
		}
	})
	check(ok == n, "принято ответов: %d (ожидали %d, по одному на игрока)", ok, n)
	check(rejected == n, "отклонено повторных: %d (ожидали %d)", rejected, n)

	_, st := call("GET", "/api/room/state?room="+code, nil)
	check(st["phase"] == "reveal", "вопрос закрылся сам, когда ответили все (фаза: %v)", st["phase"])
	sumRight, bad := 0, 0
	for _, t := range tokens {
		_, s := call("GET", "/api/room/state?room="+code+"&token="+t, nil)
		me, _ := s["me"].(object)
		ans, _ := me["answer"].(object)
		pts := num(ans["points"])
		if num(me["score"]) != pts || pts > 1000 {
			bad++
		}
		sumRight += pts
	}
	check(bad == 0, "у каждого игрока очки равны очкам за его единственный ответ (расхождений: %d)", bad)
	players, _ := st["players"].([]any)
	total := 0
	for _, p := range players {
		total += num(p.(object)["score"])
	}
	check(sumRight > 0, "кто-то ответил верно и получил очки (вариантов было %d)", len(opts))
	check(total == sumRight, "сумма очков в таблице (%d) равна сумме очков за ответы (%d)", total, sumRight)

	// ---------- 2. лента ----------
	fmt.Println("\n2. Лента: 100 одинаковых ответов на одну карточку")
	_, hello := call("POST", "/api/feed/hello", object{"name": "тест-" + suffix})
	tok := hello["token"].(string)
	_, card := call("GET", "/api/feed/next?token="+tok, nil)
	ok, rejected = 0, 0
	parallel(n, func(int) {
		s, _ := call("POST", "/api/feed/answer", object{"token": tok, "card": card["id"], "pick": 0})
		mu.Lock()
		defer mu.Unlock()
		if s == 200 {
			ok++
		} else if s == 409 {
			rejected++
		}
	})
	check(ok == 1, "принят ответов: %d (ожидали 1)", ok)
	check(rejected == n-1, "отклонено: %d (ожидали %d)", rejected, n-1)
	_, hello = call("POST", "/api/feed/hello", object{"token": tok})
	prof, _ := hello["profile"].(object)
	check(num(prof["today"]) == 1, "в профиле засчитан 1 ответ за сегодня (в профиле: %d)", num(prof["today"]))

	// ---------- 3. таблица лидеров ----------
	fmt.Println("\n3. Таблица лидеров: 100 верных ответов одного игрока одновременно")
	name := "гонка-" + suffix
	_, q := call("GET", "/api/order/question", nil)
	a, b := q["a"].(object)["id"].(string), q["b"].(object)["id"].(string)
	_, first := call("POST", "/api/order/answer", object{"player": name, "a": a, "b": b, "pick": a})
	right := a
	if first["correct"] != true {
		right = b
	}
	baseTotal := num(first["total"])
	var totals []int
	parallel(n, func(int) {
		_, r := call("POST", "/api/order/answer", object{"player": name, "a": a, "b": b, "pick": right})
		mu.Lock()
		totals = append(totals, num(r["total"]))
		mu.Unlock()
	})
	sort.Ints(totals)
	distinct := map[int]bool{}
	for _, t := range totals {
		distinct[t] = true
	}
	check(len(distinct) == n, "каждому ответу выдан свой итог без повторов (разных значений: %d из %d)", len(distinct), n)
	check(totals[len(totals)-1] == baseTotal+10*n, "итог вырос ровно на %d: было %d, стало %d", 10*n, baseTotal, totals[len(totals)-1])
	_, _ = call("GET", "/api/leaderboard", nil)

	fmt.Println()
	if failed {
		fmt.Println("ЕСТЬ ОШИБКИ")
		os.Exit(1)
	}
	fmt.Println("ВСЁ В ПОРЯДКЕ: ни одного двойного начисления и ни одного потерянного очка")
}
