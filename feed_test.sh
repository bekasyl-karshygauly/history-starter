#!/usr/bin/env bash
# Проверка «Ленты» и «Даты дня» через curl.
#
# Запуск: сначала в одном терминале `go run .`, потом во втором:
#   bash feed_test.sh                       # сервер на http://localhost:8080
#   bash feed_test.sh http://localhost:8090
#
# Нужны bash и curl (на Windows — Git Bash). Если есть ещё и psql, скрипт подсмотрит
# правильные ответы прямо в базе и проверит комбо ×2 и ×3 (10 верных подряд).
# Адрес базы берётся из DATABASE_URL, как у сервера.

BASE=${1:-http://localhost:8080}
DB=${DATABASE_URL:-postgres://postgres:postgres@localhost:5432/history}
pass=0
fail=0

# call МЕТОД АДРЕС [JSON] — делает запрос, кладёт ответ в $BODY, код ответа в $CODE
call() {
	local out
	if [ -n "$3" ]; then
		out=$(curl -s -w '\n%{http_code}' -X "$1" "$BASE$2" -H 'Content-Type: application/json' -d "$3")
	else
		out=$(curl -s -w '\n%{http_code}' -X "$1" "$BASE$2")
	fi
	CODE=${out##*$'\n'}
	BODY=${out%$'\n'*}
}

# ok ОПИСАНИЕ КОМАНДА... — печатает ✓ или ✗
ok() {
	local what=$1
	shift
	if "$@"; then
		echo "  ✓ $what"
		pass=$((pass + 1))
	else
		echo "  ✗ $what (код $CODE, ответ: ${BODY:0:200})"
		fail=$((fail + 1))
	fi
}

code_is() { [ "$CODE" = "$1" ]; }
has() { [[ "$BODY" == *"$1"* ]]; }
hasnt() { [[ "$BODY" != *"$1"* ]]; }

# field ИМЯ — значение поля из $BODY: строка "x" или число (берётся последнее вхождение)
field() {
	local v
	v=$(printf '%s' "$BODY" | sed -n 's/.*"'"$1"'":"\([^"]*\)".*/\1/p')
	[ -z "$v" ] && v=$(printf '%s' "$BODY" | sed -n 's/.*"'"$1"'":\(-\{0,1\}[0-9][0-9]*\).*/\1/p')
	printf '%s' "$v"
}

# сколько вариантов ответа в карточке
options_count() {
	printf '%s' "$BODY" | sed -n 's/.*"options":\[\([^]]*\)\].*/\1/p' | grep -o '","' | wc -l | awk '{print $1 + 1}'
}

if ! curl -s -o /dev/null "$BASE/"; then
	echo "Сервер $BASE не отвечает. Сначала запусти в другом терминале: go run ."
	exit 1
fi

echo "1. Вход в ленту"
call GET /api/feed/hello
ok "GET вместо POST: 405" code_is 405
call POST /api/feed/hello '{"name":"Тест"}'
ok "новый ученик: 200, выдан token" eval 'code_is 200 && has "\"token\":"'
TOKEN=$(field token)
ok "профиль с нуля: комбо 0, очков 0" eval 'has "\"combo\":0" && has "\"xp\":0"'
call POST /api/feed/hello "{\"token\":\"$TOKEN\"}"
ok "тот же token узнаётся, имя сохранилось" eval '[ "$(field token)" = "$TOKEN" ] && has "Тест"'

echo "2. Карточка"
call GET /api/feed/next
ok "без токена: 403" code_is 403
call GET "/api/feed/next?token=чужой"
ok "с чужим токеном: 403" code_is 403
call GET "/api/feed/next?token=$TOKEN"
ok "карточка выдана: 200" eval 'code_is 200 && has "\"options\":"'
CARD=$(field id)
ok "в карточке нет правильного ответа и пояснения" eval 'hasnt "\"correct\"" && hasnt "right_pick" && hasnt "\"info\""'

echo "3. Ответ"
call POST /api/feed/answer "{\"card\":\"$CARD\",\"pick\":0}"
ok "без токена: 403" code_is 403
call POST /api/feed/answer "{\"token\":\"чужой\",\"card\":\"$CARD\",\"pick\":0}"
ok "с чужим токеном: 403" code_is 403
call POST /api/feed/answer "{\"token\":\"$TOKEN\",\"card\":\"$CARD\",\"pick\":9}"
ok "pick 9: 400" code_is 400
call POST /api/feed/answer "{\"token\":\"$TOKEN\",\"card\":\"нет-такой\",\"pick\":0}"
ok "нет такой карточки: 409" code_is 409
call POST /api/feed/answer "{\"token\":\"$TOKEN\",\"card\":\"$CARD\",\"pick\":0}"
ok "ответ принят: 200, пришли правильный вариант и пояснение" eval 'code_is 200 && has "\"right_pick\":" && has "\"info\":"'
call POST /api/feed/answer "{\"token\":\"$TOKEN\",\"card\":\"$CARD\",\"pick\":1}"
ok "повторный ответ на ту же карточку: 409" code_is 409

echo "4. Типы карточек (листаем, пока не встретим все 6 типов, но не больше 400 карточек)"
seen=" "
order_card=""
leak=0
for i in $(seq 1 400); do
	call GET "/api/feed/next?token=$TOKEN"
	t=$(field type)
	[[ "$seen" == *" $t "* ]] || {
		seen="$seen$t "
		echo "    $t: $(printf '%s' "$BODY" | sed -n 's/.*"text":"\([^"]*\)".*/\1/p')"
	}
	[ "$t" = order ] && [ -z "$order_card" ] && order_card=$(field id)
	has '"correct"' && leak=1
	# «Где это было?» на настоящих данных редкая (место есть у 62 событий из 782), поэтому листаем до всех 6 типов
	all=1
	for need in order year place person century ruler; do [[ "$seen" == *" $need "* ]] || all=0; done
	[ "$all" = 1 ] && [ -n "$order_card" ] && break
done
ok "ни в одной карточке нет правильного ответа" [ "$leak" = 0 ]
for t in order year place person century ruler; do
	ok "встретился тип $t" eval '[[ "$seen" == *" '$t' "* ]]'
done
if [ -n "$order_card" ]; then
	call POST /api/feed/answer "{\"token\":\"$TOKEN\",\"card\":\"$order_card\",\"pick\":2}"
	ok "в «Что было раньше?» 2 варианта, pick 2: 409" code_is 409
fi

echo "5. Комбо"
# Новый ученик, чтобы комбо начиналось с нуля.
call POST /api/feed/hello '{"name":"Комбо"}'
T2=$(field token)
# answer_card ВЕРНО|НАУГАД — берёт карточку и отвечает; результат в $BODY
answer_card() {
	call GET "/api/feed/next?token=$T2"
	local id pick n
	id=$(field id)
	n=$(options_count)
	if [ "$1" = right ]; then
		pick=$(psql "$DB" -Atc "SELECT correct FROM feed_cards WHERE id = '$id'")
	elif [ "$1" = wrong ]; then
		pick=$(psql "$DB" -Atc "SELECT (correct + 1) % cardinality(options) FROM feed_cards WHERE id = '$id'")
	else
		pick=$((RANDOM % n))
	fi
	call POST /api/feed/answer "{\"token\":\"$T2\",\"card\":\"$id\",\"pick\":$pick}"
}
if command -v psql > /dev/null && psql "$DB" -Atc 'SELECT 1' > /dev/null 2>&1; then
	echo "    psql есть: отвечаем 10 раз верно, потом ошибаемся"
	good=1
	for i in $(seq 1 10); do
		answer_card right
		want=10
		[ "$i" -ge 5 ] && want=20
		[ "$i" -ge 10 ] && want=30
		if ! has '"correct":true' || [ "$(field combo)" != "$i" ] || [ "$(field points)" != "$want" ]; then
			good=0
			echo "    ответ $i: комбо $(field combo), очки $(field points), ждали $i и $want"
		fi
		[ "$i" = 5 ] && ok "5 подряд: «Комбо ×2», очки ×2 (20)" eval 'has "Комбо ×2" && [ "$(field points)" = 20 ]'
		[ "$i" = 10 ] && ok "10 подряд: «Комбо ×3», очки ×3 (30)" eval 'has "Комбо ×3" && [ "$(field points)" = 30 ]'
	done
	ok "каждый верный ответ: комбо +1, очки 10 × множитель" [ "$good" = 1 ]
	answer_card wrong
	ok "ошибка: комбо сброшено в 0, очков 0, лучшее комбо 10 осталось" eval 'has "\"correct\":false" && [ "$(field combo)" = 0 ] && [ "$(field points)" = 0 ] && has "\"best_combo\":10"'
else
	echo "    psql не найден или база недоступна: отвечаем наугад и проверяем, что комбо и очки считаются по правилам"
	combo=0
	good=1
	for i in $(seq 1 20); do
		answer_card random
		if has '"correct":true'; then
			combo=$((combo + 1))
		else
			combo=0
		fi
		mult=1
		[ "$combo" -ge 5 ] && mult=2
		[ "$combo" -ge 10 ] && mult=3
		want=$((10 * mult))
		[ "$combo" = 0 ] && want=0
		[ "$(field combo)" = "$combo" ] && [ "$(field points)" = "$want" ] || good=0
	done
	ok "20 ответов: комбо и очки совпали с правилами (последнее комбо $combo)" [ "$good" = 1 ]
fi

echo "6. Дата дня"
call GET /api/daily
ok "без токена: 403" code_is 403
call POST /api/daily/guess '{"year":1900}'
ok "попытка без токена: 403" code_is 403
call POST /api/daily/guess "{\"token\":\"$TOKEN\",\"year\":0}"
ok "год 0: 400" code_is 400
call GET "/api/daily?token=$TOKEN"
ok "загадка: 200, есть название, 6 попыток" eval 'code_is 200 && has "\"title\":" && has "\"tries\":6"'
ok "загаданного года в ответе нет" hasnt '"answer"'
echo "    дата дня #$(field number): $(field title)"
call POST /api/feed/hello "{\"token\":\"$TOKEN\"}"
xp_before=$(field xp)
# Угадываем делением пополам по подсказкам «раньше/позже».
lo=1
hi=2030
tries=0
while :; do
	guess=$(((lo + hi) / 2))
	call POST /api/daily/guess "{\"token\":\"$TOKEN\",\"year\":$guess}"
	[ "$CODE" = 200 ] || break
	tries=$((tries + 1))
	dir=$(printf '%s' "$BODY" | sed -n 's/.*"dir":"\([a-z]*\)".*/\1/p')
	echo "    попытка $tries: $guess → $dir"
	has '"finished":true' && break
	ok "пока игра идёт, года в ответе нет" hasnt '"answer"'
	[ "$dir" = up ] && lo=$((guess + 1))
	[ "$dir" = down ] && hi=$((guess - 1))
done
ok "игра закончилась, пришёл ответ" eval 'has "\"finished\":true" && has "\"answer\":"'
solved=0
has '"solved":true' && solved=1
ok "в статистике одна игра" has '"played":1'
call POST /api/daily/guess "{\"token\":\"$TOKEN\",\"year\":1900}"
ok "ещё одна попытка после конца: 409" code_is 409
call POST /api/feed/hello "{\"token\":\"$TOKEN\"}"
xp_after=$(field xp)
if [ "$solved" = 1 ]; then
	ok "угадал с $tries-й попытки: +$(((7 - tries) * 20)) очков в ленту" [ $((xp_after - xp_before)) = $(((7 - tries) * 20)) ]
else
	ok "не угадал: очки в ленте не изменились" [ "$xp_after" = "$xp_before" ]
fi

echo
echo "Итог: прошло $pass, не прошло $fail"
[ "$fail" = 0 ]
