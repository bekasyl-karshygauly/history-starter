// «Тарих Батл»: игра на весь класс.
//
// Ведущий создаёт комнату и показывает на большом экране QR-код.
// Игроки входят с телефонов, все отвечают на один и тот же вопрос на время.
// После игры ведущий видит, в каких темах ЕНТ класс ошибается чаще всего.
//
// Всё состояние игры лежит в PostgreSQL, а не в памяти сервера:
//   - сервер можно перезапустить посреди игры, комната продолжится;
//   - очки считает сама база одной командой SQL, поэтому сто одновременных
//     ответов не потеряют ни одного начисления;
//   - правильный ответ хранится только в базе и уходит клиенту лишь после
//     окончания вопроса (проверь во вкладке Network).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	mrand "math/rand"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
)

const (
	questionSeconds  = 15 // сколько секунд даётся на ответ
	graceSeconds     = 1  // запас на медленный интернет: ответ, отправленный в последнюю секунду, ещё примут
	defaultQuestions = 10
)

// ---------- данные для вопросов ----------

// flexInt читает число, как бы его ни записали в JSON: 870, "870", "ок. 870", "530 до н.э.", null.
// Если числа нет совсем, остаётся 0, и такая запись просто не пойдёт в вопросы.
type flexInt int

var firstNumber = regexp.MustCompile(`-?\d+`)

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		*f = flexInt(v)
		return nil
	}
	if m := firstNumber.FindString(s); m != "" {
		v, _ := strconv.Atoi(m)
		low := strings.ToLower(s)
		if v > 0 && (strings.Contains(low, "до н") || strings.Contains(low, "bc")) {
			v = -v // «530 до н.э.» -> -530
		}
		*f = flexInt(v)
	}
	return nil
}

// flexInts читает список номеров: [3, 12], ["3", "12"], "3, 12" или просто 12.
// Без него одна запись вида "ent_topics": "12" ломала бы чтение всего файла.
type flexInts []flexInt

func (f *flexInts) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if strings.HasPrefix(s, "[") {
		var list []flexInt
		if err := json.Unmarshal(b, &list); err != nil {
			return err
		}
		*f = list
		return nil
	}
	*f = nil
	for _, m := range firstNumber.FindAllString(strings.Trim(s, `"`), -1) {
		v, _ := strconv.Atoi(m)
		*f = append(*f, flexInt(v))
	}
	return nil
}

// flexStr читает строку, даже если в JSON записано число.
type flexStr string

func (f *flexStr) UnmarshalJSON(b []byte) error {
	*f = flexStr(strings.Trim(string(b), `"`))
	if *f == "null" {
		*f = ""
	}
	return nil
}

// Reign — кто, где и когда правил (data/reigns.json).
type Reign struct {
	PersonID  flexStr  `json:"person_id"`
	Person    string   `json:"person"`
	StateID   flexStr  `json:"state_id"`
	State     string   `json:"state"`
	Title     string   `json:"title"`
	Start     flexInt  `json:"start"`
	End       flexInt  `json:"end"`
	Subject   string   `json:"subject"`
	EntTopics flexInts `json:"ent_topics"`
}

// Person — исторический деятель (data/people.json).
type Person struct {
	Name      string   `json:"name"`
	Role      string   `json:"role"`
	Born      flexInt  `json:"born"`
	Died      flexInt  `json:"died"`
	Approx    bool     `json:"life_is_approximate"`
	Subject   string   `json:"subject"`
	EntTopics flexInts `json:"ent_topics"`
}

var (
	eventTopics = map[string][]string{} // id события -> темы ЕНТ вида "kz:12"
	topicNames  = map[string]string{}   // "kz:12" -> название темы
	reigns      []Reign                 // правления для вопроса «Кто правил?»
	people      []Person                // деятели для вопроса «Кто это?»
	placedSet   = map[string]bool{}     // id событий из placed (игра с картой): для вопроса «Где это было?»
)

// readJSON читает файл из папки data. Если файла нет, возвращает false:
// игра тогда просто обойдётся без этого типа вопросов.
func readJSON(name string, v any) bool {
	raw, err := os.ReadFile("data/" + name)
	if err != nil {
		log.Printf("батл: нет data/%s, вопросы на его основе отключены", name)
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil {
		log.Printf("батл: не смог прочитать data/%s: %v", name, err)
		return false
	}
	return true
}

// explainZero печатает, какие поля на самом деле есть в первой записи файла.
// Если в логе вышел 0, сравни этот список с тегами `json:"..."` в структурах выше.
func explainZero(what, name string, need ...string) {
	raw, err := os.ReadFile("data/" + name)
	if err != nil {
		return // про отсутствие файла readJSON уже написал
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		log.Printf("батл: %s = 0: data/%s не список записей", what, name)
		return
	}
	keys := []string{}
	for k, v := range rows[0] {
		keys = append(keys, fmt.Sprintf("%s=%v", k, v))
	}
	sort.Strings(keys)
	log.Printf("батл: %s = 0. Нужны поля %v. Первая запись data/%s: %s",
		what, need, name, strings.Join(keys, ", "))
}

func topicKeys(subject string, nums []flexInt) []string {
	if subject == "" {
		subject = "kz"
	}
	keys := []string{}
	for _, n := range nums {
		keys = append(keys, fmt.Sprintf("%s:%d", subject, n))
	}
	return keys
}

func loadBattleData() {
	var events []struct {
		ID        string   `json:"id"`
		Subject   string   `json:"subject"`
		EntTopics flexInts `json:"ent_topics"`
		Image     flexStr  `json:"image"`
		InEnt100  flexBool `json:"in_ent_100"`
	}
	readJSON("events.json", &events)
	for _, e := range events {
		eventTopics[e.ID] = topicKeys(e.Subject, e.EntTopics)
		if e.Image != "" {
			eventImage[e.ID] = string(e.Image)
		}
		if e.InEnt100 {
			ent100 = append(ent100, e.ID)
		}
	}

	var topics []struct {
		Subject string  `json:"subject"`
		N       flexInt `json:"n"`
		Name    string  `json:"name"`
	}
	readJSON("topics.json", &topics)
	for _, t := range topics {
		topicNames[topicKeys(t.Subject, []flexInt{t.N})[0]] = t.Name
	}

	// В reigns.json нет тем ЕНТ и subject. Берём их у государства: state_id ведёт в states.json.
	// Без этого вопросы «Кто правил?» не попадали в отчёт для учителя.
	var states []struct {
		ID        string   `json:"id"`
		Subject   string   `json:"subject"`
		EntTopics flexInts `json:"ent_topics"`
	}
	readJSON("states.json", &states)
	stateTopics := map[string][]flexInt{}
	stateSubject := map[string]string{}
	for _, st := range states {
		stateTopics[st.ID] = st.EntTopics
		stateSubject[st.ID] = st.Subject
	}

	var all []Reign
	readJSON("reigns.json", &all)
	for _, r := range all {
		if r.Person != "" && r.State != "" && r.End >= r.Start && r.Start != 0 {
			if len(r.EntTopics) == 0 {
				r.EntTopics = stateTopics[string(r.StateID)]
			}
			if r.Subject == "" {
				r.Subject = stateSubject[string(r.StateID)]
			}
			reigns = append(reigns, r)
		}
	}
	for _, e := range placed {
		placedSet[e.ID] = true
	}

	var allPeople []Person
	readJSON("people.json", &allPeople)
	for _, p := range allPeople {
		// Нужны имя, чем известен и годы жизни; иначе вопрос не составить.
		// Если имя написано в описании роли, ответ виден из вопроса: такого не берём.
		if p.Name != "" && p.Role != "" && p.Born != 0 && p.Died >= p.Born && !mentions(p.Role, p.Name) {
			people = append(people, p)
		}
	}
	log.Printf("батл: тем ЕНТ: %d, правлений: %d, дат из ЕНТ-100: %d, деятелей: %d",
		len(topicNames), len(reigns), len(ent100), len(people))
	if len(topicNames) == 0 {
		explainZero("тем ЕНТ", "topics.json", "subject", "n", "name")
	}
	if len(reigns) == 0 {
		explainZero("правлений", "reigns.json", "person", "state", "start", "end")
	}
	if len(ent100) == 0 {
		explainZero("дат из ЕНТ-100", "events.json", "in_ent_100", "ent_topics")
	}
	if len(people) == 0 {
		explainZero("деятелей", "people.json", "name", "role", "born", "died")
	}
}

// ---------- вопросы ----------

// Question — один вопрос комнаты. Correct и Info игрок увидит только после конца вопроса.
type Question struct {
	Type    string   // order, century, ruler, year, place, person
	Prompt  string   // текст вопроса
	Options []string // варианты ответа
	Correct int      // номер правильного варианта
	Info    string   // пояснение после ответа: даты и короткий текст
	Topics  []string // темы ЕНТ: по ним строится отчёт для учителя
}

// fmtYear пишет год как в учебнике: -530 -> «530 до н.э.»
func fmtYear(y int) string {
	if y < 0 {
		return fmt.Sprintf("%d до н.э.", -y)
	}
	return strconv.Itoa(y)
}

// yearPhrase: «1841 год», «530 год до н.э.»
func yearPhrase(y int) string {
	if y < 0 {
		return fmt.Sprintf("%d год до н.э.", -y)
	}
	return fmt.Sprintf("%d год", y)
}

// century: 1453 -> 15, -530 -> -6 (шестой век до н.э.)
func century(y int) int {
	if y < 0 {
		return -((-y-1)/100 + 1)
	}
	return (y-1)/100 + 1
}

func roman(n int) string {
	vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	syms := []string{"M", "CM", "D", "CD", "C", "XC", "L", "XL", "X", "IX", "V", "IV", "I"}
	out := ""
	for i, v := range vals {
		for n >= v {
			out += syms[i]
			n -= v
		}
	}
	return out
}

func centuryLabel(c int) string {
	if c < 0 {
		return roman(-c) + " век до н.э."
	}
	return roman(c) + " век"
}

// shuffle перемешивает варианты и возвращает новый номер правильного.
func shuffle(options []string, correct int) ([]string, int) {
	right := options[correct]
	mrand.Shuffle(len(options), func(i, j int) { options[i], options[j] = options[j], options[i] })
	for i, o := range options {
		if o == right {
			return options, i
		}
	}
	return options, 0
}

// pickEvent берёт событие с точным годом, которого ещё не было в этой комнате.
func pickEvent(used map[string]bool) (Event, bool) {
	return pickFrom(dated, used, nil)
}

// pickFrom берёт из списка событие, которого ещё не было в комнате и которое подходит под условие fits.
func pickFrom(pool []Event, used map[string]bool, fits func(Event) bool) (Event, bool) {
	if len(pool) == 0 {
		return Event{}, false
	}
	for try := 0; try < 200; try++ {
		e := pool[mrand.Intn(len(pool))]
		if !used[e.ID] && (fits == nil || fits(e)) {
			used[e.ID] = true
			return e, true
		}
	}
	return Event{}, false
}

// yearHidden: в названии нет самого года. «Восстание 1916 года» спрашивать про год нечестно.
func yearHidden(e Event) bool {
	return !strings.Contains(e.Title, strconv.Itoa(abs(e.Year)))
}

// mentions проверяет, есть ли слово word в тексте text. Сравниваем начало слова
// (первые 5 букв без учёта регистра), чтобы поймать и «Отрар», и «Осада Отрара».
func mentions(text, word string) bool {
	stem := []rune(strings.ToLower(strings.TrimSpace(word)))
	if len(stem) > 5 {
		stem = stem[:5]
	}
	return len(stem) >= 3 && strings.Contains(strings.ToLower(text), string(stem))
}

// sentence ставит точку в конце, если там ещё нет знака препинания: «1961 г.» остаётся как есть.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".!?") {
		return s
	}
	return s + "."
}

// «Что было раньше?»: два события, между ними не меньше 20 лет.
func orderQ(used map[string]bool) (Question, bool) {
	a, ok := pickEvent(used)
	if !ok {
		return Question{}, false
	}
	for try := 0; try < 200; try++ {
		b := dated[mrand.Intn(len(dated))]
		if used[b.ID] || abs(a.Year-b.Year) < 20 {
			continue
		}
		used[b.ID] = true
		correct := 0
		if b.Year < a.Year {
			correct = 1
		}
		return Question{
			Type:    "order",
			Prompt:  "Что было раньше?",
			Options: []string{a.Title, b.Title},
			Correct: correct,
			Info:    sentence(a.Title+": "+a.DateLabel) + " " + sentence(b.Title+": "+b.DateLabel),
			Topics:  append(append([]string{}, eventTopics[a.ID]...), eventTopics[b.ID]...),
		}, true
	}
	return Question{}, false
}

// «В каком веке?»: событие и четыре варианта века.
func centuryQ(used map[string]bool) (Question, bool) {
	e, ok := pickFrom(dated, used, yearHidden)
	if !ok {
		return Question{}, false
	}
	return centuryFor(e), true
}

// centuryFor строит вопрос «В каком веке?» про заданное событие. Его же берёт лента (feed.go).
func centuryFor(e Event) Question {
	c := century(e.Year)
	options := []string{centuryLabel(c)}
	for _, d := range mrand.Perm(6) { // соседние века: -3..+3 без нуля
		shift := []int{-3, -2, -1, 1, 2, 3}[d]
		other := c + shift
		if other == 0 || other > 21 || ((c > 0) != (other > 0) && abs(other) > 2) {
			continue // века «нулевого» нет, будущих тоже; далёкие века до н.э. для события н.э. слишком лёгкие
		}
		options = append(options, centuryLabel(other))
		if len(options) == 4 {
			break
		}
	}
	options, correct := shuffle(options, 0)
	info := strings.TrimSpace(sentence(e.DateLabel+", "+centuryLabel(c)) + " " + sentence(e.Text))
	return Question{
		Type:    "century",
		Prompt:  "В каком веке? " + e.Title,
		Options: options,
		Correct: correct,
		Info:    info,
		Topics:  eventTopics[e.ID],
	}
}

// «Кто правил?»: государство и год, четыре правителя на выбор.
func rulerQ(used map[string]bool) (Question, bool) {
	if len(reigns) < 4 {
		return Question{}, false
	}
	for try := 0; try < 100; try++ {
		r := reigns[mrand.Intn(len(reigns))]
		key := "reign:" + string(r.PersonID) + ":" + r.State
		if used[key] {
			continue
		}
		year := int(r.Start) + mrand.Intn(int(r.End-r.Start)+1)

		// Неверные варианты: правители, которые в этом году в этом государстве НЕ правили.
		// Сначала берём правителей того же государства: так вопрос честнее и труднее.
		ruledThen := map[string]bool{}
		for _, o := range reigns {
			if o.State == r.State && int(o.Start) <= year && year <= int(o.End) {
				ruledThen[o.Person] = true
			}
		}
		// Потом правители других государств, которые жили не дальше 150 лет от этого года:
		// к Хулагу в варианты лучше пойдёт Хубилай, чем Рузвельт.
		same, near, other := []string{}, []string{}, []string{}
		seen := map[string]bool{r.Person: true}
		for _, i := range mrand.Perm(len(reigns)) {
			o := reigns[i]
			if seen[o.Person] || ruledThen[o.Person] {
				continue
			}
			seen[o.Person] = true
			switch {
			case o.State == r.State:
				same = append(same, o.Person)
			case abs(int(o.Start)-year) <= 150:
				near = append(near, o.Person)
			default:
				other = append(other, o.Person)
			}
		}
		wrong := append(append(same, near...), other...)
		if len(wrong) < 3 {
			continue
		}
		used[key] = true
		options, correct := shuffle([]string{r.Person, wrong[0], wrong[1], wrong[2]}, 0)
		who := r.Person
		if r.Title != "" {
			who += ", " + r.Title
		}
		return Question{
			Type:    "ruler",
			Prompt:  fmt.Sprintf("Кто правил: %s, %s?", r.State, yearPhrase(year)),
			Options: options,
			Correct: correct,
			Info:    fmt.Sprintf("%s: %s, годы правления %s–%s.", r.State, who, fmtYear(int(r.Start)), fmtYear(int(r.End))),
			Topics:  topicKeys(r.Subject, r.EntTopics),
		}, true
	}
	return Question{}, false
}

// yearOK: про это событие можно спросить точный год. Год должен быть один (не «1836–1838»)
// и не должен стоять в самом названии («Восстание 1916 года»).
func yearOK(e Event) bool {
	return e.Year != 0 && e.Start == e.End && yearHidden(e)
}

// placeOK: про это событие можно спросить место. Оно есть в игре с картой
// и место не написано в названии: «Осада Отрара» -> «Отрар» слишком просто.
func placeOK(e Event) bool {
	return placedSet[e.ID] && !placeShown(e.Title, e.Place)
}

// placeShown: есть ли в названии события хоть одно имя места. В данных место пишется
// с прежними названиями: «Алматы (Верный, Алма-Ата)», «Астана (Акмола, Целиноград)».
// Поэтому проверяем каждое слово: «В Алма-Ате…» и «освоение целинных земель» тоже выдают ответ.
func placeShown(title, place string) bool {
	for _, w := range strings.FieldsFunc(place, func(r rune) bool {
		return !unicode.IsLetter(r) && r != '-'
	}) {
		if len([]rune(w)) >= 4 && mentions(title, w) {
			return true
		}
	}
	return false
}

// «В каком году?»: дата из ста главных дат ЕНТ и четыре года на выбор.
func yearQ(used map[string]bool) (Question, bool) {
	pool := []Event{}
	for _, e := range dated {
		if contains(ent100, e.ID) { // ent100 — список из feed.go
			pool = append(pool, e)
		}
	}
	if len(pool) < 4 {
		pool = dated // в наборе нет отметок ЕНТ-100: берём любые даты
	}
	e, ok := pickFrom(pool, used, yearOK)
	if !ok {
		return Question{}, false
	}
	return yearFor(e), true
}

// yearFor строит вопрос «В каком году?» про заданное событие. Его же берёт лента (feed.go).
func yearFor(e Event) Question {
	// Неверные варианты: годы других событий той же истории (kz или world) не дальше 60 лет,
	// чтобы не угадать по эпохе.
	seen := map[int]bool{e.Year: true}
	years := []int{e.Year}
	near := []int{}
	for _, o := range byID {
		if o.Subject == e.Subject && o.Start == o.End && !seen[o.Year] && abs(o.Year-e.Year) <= 60 {
			seen[o.Year] = true
			near = append(near, o.Year)
		}
	}
	for _, i := range mrand.Perm(len(near)) {
		if len(years) == 4 {
			break
		}
		years = append(years, near[i])
	}
	// Если соседних дат мало, добираем близкие годы.
	for _, d := range mrand.Perm(6) {
		if len(years) == 4 {
			break
		}
		y := e.Year + []int{-10, -5, -3, 3, 5, 10}[d]
		if !seen[y] && y != 0 && y <= 2025 {
			seen[y] = true
			years = append(years, y)
		}
	}
	options := []string{}
	for _, y := range years {
		options = append(options, fmtYear(y))
	}
	options, correct := shuffle(options, 0)
	return Question{
		Type:    "year",
		Prompt:  "В каком году? " + e.Title,
		Options: options,
		Correct: correct,
		Info:    strings.TrimSpace(sentence(e.Title+": "+e.DateLabel) + " " + sentence(e.Text)),
		Topics:  eventTopics[e.ID],
	}
}

// «Где это было?»: событие и четыре места на выбор. Берём те же события, что в игре с картой.
func placeQ(used map[string]bool) (Question, bool) {
	e, ok := pickFrom(placed, used, placeOK)
	if !ok {
		return Question{}, false
	}
	return placeFor(e)
}

// placeFor строит вопрос «Где это было?» про заданное событие. Его же берёт лента (feed.go).
func placeFor(e Event) (Question, bool) {
	options := []string{e.Place}
	seen := map[string]bool{e.Place: true}
	for _, i := range mrand.Perm(len(placed)) {
		p := placed[i].Place
		if !seen[p] && !placeShown(e.Title, p) {
			seen[p] = true
			options = append(options, p)
			if len(options) == 4 {
				break
			}
		}
	}
	if len(options) < 4 {
		return Question{}, false // в наборе меньше четырёх разных мест
	}
	options, correct := shuffle(options, 0)
	return Question{
		Type:    "place",
		Prompt:  "Где это было? " + e.Title,
		Options: options,
		Correct: correct,
		Info:    strings.TrimSpace(sentence(e.Title+": "+e.Place+", "+e.DateLabel) + " " + sentence(e.Text)),
		Topics:  eventTopics[e.ID],
	}, true
}

// capitalize делает первую букву заглавной: «поэт» -> «Поэт».
func capitalize(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = []rune(strings.ToUpper(string(r[0])))[0]
	}
	return string(r)
}

// lifeYears пишет годы жизни: «1845–1904», для приблизительных «около 870–950».
func lifeYears(p Person) string {
	s := fmtYear(int(p.Born)) + "–" + fmtYear(int(p.Died))
	if p.Born < 0 && p.Died < 0 { // «600 до н.э.–530 до н.э.» -> «600–530 до н.э.»
		s = fmt.Sprintf("%d–%d до н.э.", -p.Born, -p.Died)
	}
	if p.Approx {
		s = "около " + s
	}
	return s
}

// «Кто это?»: чем известен человек и годы жизни, четыре имени на выбор.
func personQ(used map[string]bool) (Question, bool) {
	if len(people) < 4 {
		return Question{}, false
	}
	for try := 0; try < 100; try++ {
		p := people[mrand.Intn(len(people))]
		if used["person:"+p.Name] {
			continue
		}
		used["person:"+p.Name] = true
		// Неверные варианты: сначала современники (рождены не дальше 150 лет), так труднее.
		// Неверные варианты по порядку: современники из той же истории (kz или world),
		// потом остальные из той же истории, потом современники из другой, потом все.
		// Иначе к Данте в варианты попадают казахские ханы, и ответ очевиден.
		tiers := [4][]string{}
		for _, i := range mrand.Perm(len(people)) {
			o := people[i]
			if o.Name == p.Name {
				continue
			}
			tier := 0
			if o.Subject != p.Subject {
				tier = 2
			}
			if abs(int(o.Born-p.Born)) > 150 {
				tier++
			}
			tiers[tier] = append(tiers[tier], o.Name)
		}
		wrong := append(append(append(tiers[0], tiers[1]...), tiers[2]...), tiers[3]...)
		options, correct := shuffle([]string{p.Name, wrong[0], wrong[1], wrong[2]}, 0)
		return Question{
			Type:    "person",
			Prompt:  fmt.Sprintf("Кто это? %s, годы жизни: %s", capitalize(p.Role), lifeYears(p)),
			Options: options,
			Correct: correct,
			Info:    sentence(fmt.Sprintf("%s (%s): %s", p.Name, lifeYears(p), p.Role)),
			Topics:  topicKeys(p.Subject, p.EntTopics),
		}, true
	}
	return Question{}, false
}

// makeQuestions собирает игру: типы вопросов идут по кругу,
// а если для какого-то типа нет данных, его место занимает другой.
func makeQuestions(count int) []Question {
	makers := []func(map[string]bool) (Question, bool){orderQ, yearQ, placeQ, centuryQ, rulerQ, personQ}
	used := map[string]bool{}
	list := []Question{}
	for i := 0; len(list) < count && i < count*5; i++ {
		if q, ok := makers[i%len(makers)](used); ok {
			list = append(list, q)
		}
	}
	return list
}

// ---------- таблицы ----------

func createBattleTables(ctx context.Context) error {
	_, err := db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS rooms (
			code         TEXT PRIMARY KEY,           -- 4 цифры, их вводят или сканируют
			host_key     TEXT NOT NULL,              -- секрет ведущего: только он листает вопросы
			phase        TEXT NOT NULL DEFAULT 'lobby'
			             CHECK (phase IN ('lobby', 'question', 'reveal', 'end')),
			q_num        INT NOT NULL DEFAULT 0,     -- номер текущего вопроса, с 1
			total_q      INT NOT NULL DEFAULT 10 CHECK (total_q BETWEEN 1 AND 30),
			q_started_at TIMESTAMPTZ,                -- когда открылся текущий вопрос: время считает сервер
			created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS room_players (
			room      TEXT NOT NULL REFERENCES rooms(code) ON DELETE CASCADE,
			name      TEXT NOT NULL,
			token     TEXT NOT NULL UNIQUE,          -- секрет игрока: за него не ответит сосед
			score     INT NOT NULL DEFAULT 0 CHECK (score >= 0),
			joined_q  INT NOT NULL DEFAULT 1,        -- с какого вопроса играет (для честного отчёта)
			joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (room, name)
		);
		CREATE TABLE IF NOT EXISTS room_questions (
			room    TEXT NOT NULL REFERENCES rooms(code) ON DELETE CASCADE,
			n       INT NOT NULL,
			type    TEXT NOT NULL,
			prompt  TEXT NOT NULL,
			options TEXT[] NOT NULL,
			correct INT NOT NULL,                    -- правильный ответ живёт только здесь
			info    TEXT NOT NULL DEFAULT '',
			topics  TEXT[] NOT NULL DEFAULT '{}',
			PRIMARY KEY (room, n)
		);
		CREATE TABLE IF NOT EXISTS room_answers (
			room       TEXT NOT NULL,
			n          INT NOT NULL,
			player     TEXT NOT NULL,
			pick       INT NOT NULL,
			correct    BOOLEAN NOT NULL,
			points     INT NOT NULL CHECK (points >= 0),
			ms         INT NOT NULL,                 -- за сколько миллисекунд ответил
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (room, n, player),           -- второй ответ на тот же вопрос база не примет
			FOREIGN KEY (room, n) REFERENCES room_questions ON DELETE CASCADE,
			FOREIGN KEY (room, player) REFERENCES room_players ON DELETE CASCADE
		);`)
	return err
}

// setupBattle вызывается из main: таблицы, данные, адреса.
func setupBattle(ctx context.Context) error {
	if err := createBattleTables(ctx); err != nil {
		return err
	}
	loadBattleData()
	http.HandleFunc("/api/room/create", roomCreate)
	http.HandleFunc("/api/room/join", roomJoin)
	http.HandleFunc("/api/room/start", roomStart)
	http.HandleFunc("/api/room/next", roomNext)
	http.HandleFunc("/api/room/state", roomState)
	http.HandleFunc("/api/room/answer", roomAnswer)
	http.HandleFunc("/api/room/report", roomReport)
	return nil
}

// ---------- помощники ----------

func secret() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// readBody проверяет метод POST и читает JSON. При ошибке сам отвечает клиенту.
func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "этот адрес принимает только POST", http.StatusMethodNotAllowed) // 405
		return false
	}
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, "в теле запроса должен быть JSON", http.StatusBadRequest) // 400
		return false
	}
	return true
}

func dbFail(w http.ResponseWriter, err error) {
	log.Println("ошибка базы:", err)
	http.Error(w, "ошибка сервера", http.StatusInternalServerError) // 500
}

// tick закрывает вопрос, если время вышло или ответили все игроки.
// Отдельного таймера на сервере нет: проверка идёт при каждом запросе состояния,
// поэтому после перезапуска сервера ничего не теряется.
func tick(ctx context.Context, room string) error {
	_, err := db.Exec(ctx, `
		UPDATE rooms r SET phase = 'reveal'
		WHERE code = $1 AND phase = 'question' AND (
			now() >= q_started_at + make_interval(secs => $2)
			OR (SELECT count(*) FROM room_answers a WHERE a.room = r.code AND a.n = r.q_num)
			   >= (SELECT count(*) FROM room_players p WHERE p.room = r.code)
		)`, room, float64(questionSeconds+graceSeconds))
	return err
}

// ---------- адреса ----------

// POST /api/room/create — новая комната. Ответ: код комнаты и секрет ведущего.
func roomCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Questions int `json:"questions"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if in.Questions < 1 || in.Questions > 30 {
		in.Questions = defaultQuestions
	}
	key := secret()
	for try := 0; try < 20; try++ {
		code := strconv.Itoa(1000 + mrand.Intn(9000))
		var got string
		err := db.QueryRow(r.Context(),
			`INSERT INTO rooms (code, host_key, total_q) VALUES ($1, $2, $3)
			 ON CONFLICT (code) DO NOTHING RETURNING code`, code, key, in.Questions).Scan(&got)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // такой код уже занят, пробуем другой
		}
		if err != nil {
			dbFail(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{ // 201
			"room":     code,
			"host_key": key,
			"join_url": "/play.html?room=" + code,
		})
		return
	}
	http.Error(w, "не нашлось свободного кода комнаты", http.StatusServiceUnavailable) // 503
}

// POST /api/room/join — игрок входит в комнату. Ответ: секрет игрока (token).
func roomJoin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Room   string `json:"room"`
		Player string `json:"player"`
	}
	if !readBody(w, r, &in) {
		return
	}
	in.Player = cleanName(in.Player)
	if in.Player == "" {
		http.Error(w, "нужно имя игрока", http.StatusBadRequest) // 400
		return
	}
	token := secret()
	// Опоздавший играет с текущего вопроса; в отчёте прошлые вопросы ему не засчитываются.
	var name string
	err := db.QueryRow(r.Context(), `
		INSERT INTO room_players (room, name, token, joined_q)
		SELECT code, $2, $3, CASE phase WHEN 'lobby' THEN 1 WHEN 'question' THEN q_num ELSE q_num + 1 END
		FROM rooms WHERE code = $1 AND phase <> 'end'
		ON CONFLICT (room, name) DO NOTHING
		RETURNING name`, in.Room, in.Player, token).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		var phase string
		if db.QueryRow(r.Context(), `SELECT phase FROM rooms WHERE code = $1`, in.Room).Scan(&phase) != nil {
			http.Error(w, "комнаты с таким кодом нет", http.StatusNotFound) // 404
		} else if phase == "end" {
			http.Error(w, "игра в этой комнате уже закончилась", http.StatusConflict) // 409
		} else {
			http.Error(w, "это имя уже занято в комнате, возьми другое", http.StatusConflict) // 409
		}
		return
	}
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"player": name, "token": token})
}

// checkHost проверяет секрет ведущего. При ошибке сам отвечает клиенту.
func checkHost(w http.ResponseWriter, r *http.Request, room, key string) (phase string, ok bool) {
	var realKey string
	err := db.QueryRow(r.Context(), `SELECT host_key, phase FROM rooms WHERE code = $1`, room).Scan(&realKey, &phase)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "комнаты с таким кодом нет", http.StatusNotFound) // 404
		return "", false
	}
	if err != nil {
		dbFail(w, err)
		return "", false
	}
	if key != realKey {
		http.Error(w, "управлять комнатой может только ведущий", http.StatusForbidden) // 403
		return "", false
	}
	return phase, true
}

// POST /api/room/start — ведущий начинает игру: сервер готовит все вопросы сразу.
func roomStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Room    string `json:"room"`
		HostKey string `json:"host_key"`
	}
	if !readBody(w, r, &in) {
		return
	}
	phase, ok := checkHost(w, r, in.Room, in.HostKey)
	if !ok {
		return
	}
	if phase != "lobby" {
		http.Error(w, "игра уже идёт", http.StatusConflict) // 409
		return
	}
	var players, total int
	db.QueryRow(r.Context(), `SELECT count(*) FROM room_players WHERE room = $1`, in.Room).Scan(&players)
	db.QueryRow(r.Context(), `SELECT total_q FROM rooms WHERE code = $1`, in.Room).Scan(&total)
	if players == 0 {
		http.Error(w, "в комнате ещё нет игроков", http.StatusConflict) // 409
		return
	}
	questions := makeQuestions(total)
	if len(questions) == 0 {
		http.Error(w, "не из чего составить вопросы: проверь папку data", http.StatusInternalServerError)
		return
	}

	// Вопросы и смена фазы в одной транзакции: либо всё, либо ничего.
	err := pgx.BeginFunc(r.Context(), db, func(tx pgx.Tx) error {
		for i, q := range questions {
			if _, err := tx.Exec(r.Context(),
				`INSERT INTO room_questions (room, n, type, prompt, options, correct, info, topics)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
				in.Room, i+1, q.Type, q.Prompt, q.Options, q.Correct, q.Info, q.Topics); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(r.Context(),
			`UPDATE rooms SET phase = 'question', q_num = 1, total_q = $2, q_started_at = now()
			 WHERE code = $1 AND phase = 'lobby'`, in.Room, len(questions))
		if err == nil && tag.RowsAffected() == 0 {
			err = errors.New("комнату уже запустили")
		}
		return err
	})
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "total": len(questions)})
}

// POST /api/room/next — ведущий листает: вопрос -> ответ -> следующий вопрос -> ... -> итоги.
func roomNext(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Room    string `json:"room"`
		HostKey string `json:"host_key"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if _, ok := checkHost(w, r, in.Room, in.HostKey); !ok {
		return
	}
	// В правой части SET стоят старые значения строки, поэтому всё решается одной командой.
	var phase string
	var n int
	err := db.QueryRow(r.Context(), `
		UPDATE rooms SET
			phase = CASE WHEN phase = 'question' THEN 'reveal'
			             WHEN q_num < total_q THEN 'question' ELSE 'end' END,
			q_num = CASE WHEN phase = 'reveal' AND q_num < total_q THEN q_num + 1 ELSE q_num END,
			q_started_at = CASE WHEN phase = 'reveal' AND q_num < total_q THEN now() ELSE q_started_at END
		WHERE code = $1 AND phase IN ('question', 'reveal')
		RETURNING phase, q_num`, in.Room).Scan(&phase, &n)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "листать можно только во время игры", http.StatusConflict) // 409
		return
	}
	if err != nil {
		dbFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"phase": phase, "n": n})
}

// POST /api/room/answer — ответ игрока. Верно ли, игрок узнает, когда вопрос закроется.
func roomAnswer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Room  string `json:"room"`
		Token string `json:"token"`
		N     int    `json:"n"`
		Pick  int    `json:"pick"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if in.Pick < 0 || in.Pick > 3 {
		http.Error(w, "pick: номер варианта от 0 до 3", http.StatusBadRequest) // 400
		return
	}
	// Одна команда: найти игрока по секрету, проверить, что вопрос открыт и время не вышло,
	// записать ответ (второй раз база не даст: первичный ключ) и прибавить очки.
	// Очки: 500 за верный ответ и ещё до 500 за скорость.
	var points int
	err := db.QueryRow(r.Context(), `
		WITH q AS (
			SELECT r.code, r.q_num, p.name, qq.correct AS right_pick,
			       EXTRACT(EPOCH FROM now() - r.q_started_at)::float8 AS sec
			FROM rooms r
			JOIN room_questions qq ON qq.room = r.code AND qq.n = r.q_num
			JOIN room_players p ON p.room = r.code AND p.token = $2
			WHERE r.code = $1 AND r.q_num = $3 AND r.phase = 'question'
			  AND $4 < cardinality(qq.options)              -- в «Что было раньше?» всего 2 варианта
			  AND now() < r.q_started_at + make_interval(secs => $5)
		), ins AS (
			INSERT INTO room_answers (room, n, player, pick, correct, points, ms)
			SELECT code, q_num, name, $4, right_pick = $4,
			       CASE WHEN right_pick = $4
			            THEN 500 + round(500 * GREATEST(0, 1 - sec / $6))::int ELSE 0 END,
			       (sec * 1000)::int
			FROM q
			ON CONFLICT (room, n, player) DO NOTHING
			RETURNING room, player, points
		)
		UPDATE room_players p SET score = p.score + ins.points
		FROM ins WHERE p.room = ins.room AND p.name = ins.player
		RETURNING ins.points`,
		in.Room, in.Token, in.N, in.Pick,
		float64(questionSeconds+graceSeconds), float64(questionSeconds)).Scan(&points)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "ответ не принят: время вышло, ответ уже был, игрок не в комнате или такого варианта нет", http.StatusConflict) // 409
		return
	}
	if err != nil {
		dbFail(w, err)
		return
	}
	tick(r.Context(), in.Room) // если ответили все, вопрос закроется сразу
	writeJSON(w, http.StatusOK, map[string]any{"accepted": true})
}

// GET /api/room/state?room=1234&token=... — всё, что нужно экрану ведущего и телефону игрока.
// Экраны спрашивают его раз в секунду. Без token приходит общий вид (для большого экрана).
func roomState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "состояние берут методом GET", http.StatusMethodNotAllowed) // 405
		return
	}
	ctx := r.Context()
	room := r.URL.Query().Get("room")
	token := r.URL.Query().Get("token")
	if err := tick(ctx, room); err != nil {
		dbFail(w, err)
		return
	}

	var phase string
	var n, total int
	var left float64
	err := db.QueryRow(ctx, `
		SELECT phase, q_num, total_q,
		       COALESCE(GREATEST(0, $2 - EXTRACT(EPOCH FROM now() - q_started_at)::float8), 0)
		FROM rooms WHERE code = $1`, room, float64(questionSeconds)).Scan(&phase, &n, &total, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "комнаты с таким кодом нет", http.StatusNotFound) // 404
		return
	}
	if err != nil {
		dbFail(w, err)
		return
	}
	out := map[string]any{"room": room, "phase": phase, "n": n, "total": total}

	type Player struct {
		Name  string `json:"name"`
		Score int    `json:"score"`
	}
	players := []Player{}
	rows, err := db.Query(ctx,
		`SELECT name, score FROM room_players WHERE room = $1 ORDER BY score DESC, joined_at`, room)
	if err != nil {
		dbFail(w, err)
		return
	}
	for rows.Next() {
		var p Player
		rows.Scan(&p.Name, &p.Score)
		players = append(players, p)
	}
	rows.Close()
	out["players"] = players

	if phase == "question" || phase == "reveal" {
		var typ, prompt, info string
		var options []string
		var correct, answered int
		err := db.QueryRow(ctx, `
			SELECT type, prompt, options, correct, info,
			       (SELECT count(*) FROM room_answers a WHERE a.room = q.room AND a.n = q.n)
			FROM room_questions q WHERE room = $1 AND n = $2`, room, n).
			Scan(&typ, &prompt, &options, &correct, &info, &answered)
		if err != nil {
			dbFail(w, err)
			return
		}
		out["question"] = map[string]any{"type": typ, "text": prompt, "options": options}
		out["answered"] = answered
		if phase == "question" {
			out["seconds_left"] = int(left + 0.999) // округляем вверх: 0 появится, только когда время вышло
		} else {
			// Правильный ответ уходит клиенту только сейчас, когда вопрос закрыт.
			out["correct"] = correct
			out["info"] = info
		}
	}

	if token != "" {
		var me struct {
			Name   string `json:"name"`
			Score  int    `json:"score"`
			Place  int    `json:"place"`
			Answer any    `json:"answer"` // null, если на текущий вопрос ещё не отвечал
		}
		if db.QueryRow(ctx, `SELECT name, score FROM room_players WHERE room = $1 AND token = $2`,
			room, token).Scan(&me.Name, &me.Score) == nil {
			for i, p := range players {
				if p.Name == me.Name {
					me.Place = i + 1
				}
			}
			var pick, points int
			var correct bool
			if db.QueryRow(ctx, `SELECT pick, correct, points FROM room_answers WHERE room = $1 AND n = $2 AND player = $3`,
				room, n, me.Name).Scan(&pick, &correct, &points) == nil {
				answer := map[string]any{"pick": pick}
				if phase != "question" { // пока вопрос открыт, не подсказываем, верно ли
					answer["correct"] = correct
					answer["points"] = points
				}
				me.Answer = answer
			}
			out["me"] = me
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/room/report?room=1234 — отчёт для учителя: какие темы ЕНТ класс знает хуже всего.
// Кто не успел ответить, тому вопрос засчитан как ошибка.
func roomReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "отчёт берут методом GET", http.StatusMethodNotAllowed) // 405
		return
	}
	ctx := r.Context()
	room := r.URL.Query().Get("room")
	tick(ctx, room)

	// Закрытые вопросы: все до текущего, и текущий, если он уже не открыт.
	const closed = `
		FROM room_questions q
		JOIN rooms r ON r.code = q.room
		JOIN room_players p ON p.room = q.room AND q.n >= p.joined_q
		LEFT JOIN room_answers a ON a.room = q.room AND a.n = q.n AND a.player = p.name`
	const closedWhere = `
		WHERE q.room = $1 AND r.phase <> 'lobby' AND (q.n < r.q_num OR r.phase <> 'question')`

	type Topic struct {
		Topic    string `json:"topic"`
		Name     string `json:"name"`
		Answers  int    `json:"answers"`
		Wrong    int    `json:"wrong"`
		WrongPct int    `json:"wrong_pct"`
	}
	topics := []Topic{}
	rows, err := db.Query(ctx, `
		SELECT t, count(*), count(*) FILTER (WHERE a.correct IS NOT TRUE)
		`+closed+`
		CROSS JOIN LATERAL unnest(q.topics) t
		`+closedWhere+`
		GROUP BY t`, room)
	if err != nil {
		dbFail(w, err)
		return
	}
	for rows.Next() {
		var t Topic
		rows.Scan(&t.Topic, &t.Answers, &t.Wrong)
		t.Name = topicNames[t.Topic]
		if t.Name == "" {
			t.Name = "Тема " + t.Topic
		}
		t.WrongPct = 100 * t.Wrong / t.Answers
		topics = append(topics, t)
	}
	rows.Close()
	sort.Slice(topics, func(i, j int) bool {
		if topics[i].WrongPct != topics[j].WrongPct {
			return topics[i].WrongPct > topics[j].WrongPct
		}
		return topics[i].Answers > topics[j].Answers
	})

	type Q struct {
		N          int     `json:"n"`
		Text       string  `json:"text"`
		Answers    int     `json:"answers"`
		Right      int     `json:"right"`
		RightPct   int     `json:"right_pct"`
		AvgSeconds float64 `json:"avg_seconds"`
	}
	questions := []Q{}
	rows, err = db.Query(ctx, `
		SELECT q.n, q.prompt, count(*), count(*) FILTER (WHERE a.correct),
		       COALESCE(round(avg(a.ms) / 1000.0, 1), 0)::float8
		`+closed+closedWhere+`
		GROUP BY q.n, q.prompt ORDER BY q.n`, room)
	if err != nil {
		dbFail(w, err)
		return
	}
	for rows.Next() {
		var q Q
		rows.Scan(&q.N, &q.Text, &q.Answers, &q.Right, &q.AvgSeconds)
		if q.Answers > 0 {
			q.RightPct = 100 * q.Right / q.Answers
		}
		questions = append(questions, q)
	}
	rows.Close()

	writeJSON(w, http.StatusOK, map[string]any{"topics": topics, "questions": questions})
}
