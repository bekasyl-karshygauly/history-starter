#!/usr/bin/env bash
# Проверка всех адресов «Тарих Батла» через curl.
#
# Запуск: сначала в одном терминале `go run .`, потом во втором:
#   bash battle_test.sh                 # сервер на http://localhost:8080
#   bash battle_test.sh http://localhost:8090
#   FAST=1 bash battle_test.sh          # без проверки таймера (она ждёт 17 секунд)
#
# Нужны только bash и curl. На Windows запускай в Git Bash.
# Каждая строка вывода — одна проверка: ✓ прошла, ✗ нет. В конце итог.

BASE=${1:-http://localhost:8080}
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

# ok ОПИСАНИЕ УСЛОВИЕ... — печатает ✓ или ✗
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

# field ИМЯ — достаёт из $BODY значение поля: строку "x" или число
field() {
	local v
	v=$(printf '%s' "$BODY" | sed -n 's/.*"'"$1"'":"\([^"]*\)".*/\1/p')
	[ -z "$v" ] && v=$(printf '%s' "$BODY" | sed -n 's/.*"'"$1"'":\(-\{0,1\}[0-9][0-9]*\).*/\1/p')
	printf '%s' "$v"
}

if ! curl -s -o /dev/null "$BASE/"; then
	echo "Сервер $BASE не отвечает. Сначала запусти в другом терминале: go run ."
	exit 1
fi

echo "1. Создание комнаты"
call GET /api/room/create
ok "GET вместо POST: 405" code_is 405
call POST /api/room/create 'не json'
ok "тело не JSON: 400" code_is 400
call POST /api/room/create '{"questions":6}'
ok "комната создана: 201" code_is 201
ROOM=$(field room)
KEY=$(field host_key)
ok "в ответе есть код комнаты и секрет ведущего" eval '[ -n "$ROOM" ] && [ -n "$KEY" ]'
echo "    комната $ROOM"

echo "2. Вход игроков"
call POST /api/room/join "{\"room\":\"$ROOM\",\"player\":\"Асель\"}"
ok "Асель вошла: 200" code_is 200
T1=$(field token)
call POST /api/room/join "{\"room\":\"$ROOM\",\"player\":\"Данияр\"}"
T2=$(field token)
ok "Данияр вошёл, у игроков разные секреты" eval '[ -n "$T2" ] && [ "$T1" != "$T2" ]'
call POST /api/room/join "{\"room\":\"$ROOM\",\"player\":\"Асель\"}"
ok "второй раз имя Асель не дают: 409" code_is 409
call POST /api/room/join "{\"room\":\"$ROOM\",\"player\":\"   \"}"
ok "пустое имя: 400" code_is 400
call POST /api/room/join '{"room":"0000","player":"Кто-то"}'
ok "нет такой комнаты: 404" code_is 404

echo "3. Лобби"
call GET "/api/room/state?room=$ROOM"
ok "фаза lobby, оба игрока на экране" eval 'has "\"phase\":\"lobby\"" && has "Асель" && has "Данияр"'
call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T1\",\"n\":1,\"pick\":0}"
ok "ответ до старта не принят: 409" code_is 409

echo "4. Старт"
call POST /api/room/start "{\"room\":\"$ROOM\",\"host_key\":\"чужой\"}"
ok "старт с чужим секретом: 403" code_is 403
call POST /api/room/next "{\"room\":\"$ROOM\",\"host_key\":\"$KEY\"}"
ok "листать до старта нельзя: 409" code_is 409
call POST /api/room/start "{\"room\":\"$ROOM\",\"host_key\":\"$KEY\"}"
ok "игра началась: 200" code_is 200
TOTAL=$(field total)
call POST /api/room/start "{\"room\":\"$ROOM\",\"host_key\":\"$KEY\"}"
ok "второй старт: 409" code_is 409

echo "5. Вопросы"
n=1
while [ "$n" -le "$TOTAL" ]; do
	call GET "/api/room/state?room=$ROOM&token=$T1"
	type=$(field type)
	echo "    вопрос $n: $type — $(printf '%s' "$BODY" | sed -n 's/.*"text":"\([^"]*\)".*/\1/p')"
	ok "идёт вопрос $n, таймер считает сервер" eval 'has "\"phase\":\"question\"" && has "\"seconds_left\":"'
	ok "в вопросе нет правильного ответа и пояснения" eval 'hasnt "\"correct\"" && hasnt "\"info\""'
	ok "мой ответ пока null" has '"answer":null'

	if [ "$n" = 1 ]; then
		call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T1\",\"n\":1,\"pick\":7}"
		ok "pick 7: 400" code_is 400
		call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T1\",\"n\":2,\"pick\":0}"
		ok "ответ на чужой номер вопроса: 409" code_is 409
		call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"не-игрок\",\"n\":1,\"pick\":0}"
		ok "ответ с чужим секретом: 409" code_is 409
	fi
	if [ "$type" = order ]; then
		call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T1\",\"n\":$n,\"pick\":2}"
		ok "в «Что было раньше?» 2 варианта, pick 2 не принят: 409" code_is 409
	fi

	call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T1\",\"n\":$n,\"pick\":0}"
	ok "Асель ответила: 200" code_is 200
	call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T1\",\"n\":$n,\"pick\":1}"
	ok "второй ответ Асель не принят: 409" code_is 409
	call GET "/api/room/state?room=$ROOM&token=$T1"
	ok "пока Данияр думает, верно ли — не видно" eval 'has "\"answer\":{\"pick\":0}" && hasnt "\"correct\""'

	if [ "$n" = 2 ]; then
		# Данияр не отвечает: ведущий закрывает вопрос сам
		call POST /api/room/next "{\"room\":\"$ROOM\",\"host_key\":\"чужой\"}"
		ok "листать с чужим секретом: 403" code_is 403
		call POST /api/room/next "{\"room\":\"$ROOM\",\"host_key\":\"$KEY\"}"
		ok "ведущий закрыл вопрос досрочно" has '"phase":"reveal"'
	else
		call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T2\",\"n\":$n,\"pick\":1}"
		ok "Данияр ответил: 200" code_is 200
	fi

	call GET "/api/room/state?room=$ROOM&token=$T1"
	ok "вопрос закрыт: reveal, есть correct и info" eval 'has "\"phase\":\"reveal\"" && has "\"correct\":" && has "\"info\":"'
	ok "Асель видит, верно ли и сколько очков" eval 'has "\"answer\":{\"correct\":" && has "\"points\":"'
	call POST /api/room/answer "{\"room\":\"$ROOM\",\"token\":\"$T2\",\"n\":$n,\"pick\":0}"
	ok "после закрытия ответ не принят: 409" code_is 409

	call POST /api/room/next "{\"room\":\"$ROOM\",\"host_key\":\"$KEY\"}"
	n=$((n + 1))
done

echo "6. Конец игры"
call GET "/api/room/state?room=$ROOM"
ok "фаза end" has '"phase":"end"'
echo "    игроки: $(printf '%s' "$BODY" | sed -n 's/.*"players":\(\[[^]]*\]\).*/\1/p')"
call POST /api/room/next "{\"room\":\"$ROOM\",\"host_key\":\"$KEY\"}"
ok "листать после конца: 409" code_is 409
call POST /api/room/join "{\"room\":\"$ROOM\",\"player\":\"Опоздавший\"}"
ok "войти после конца нельзя: 409" code_is 409

echo "7. Отчёт по темам ЕНТ"
call GET "/api/room/report?room=$ROOM"
ok "отчёт: 200, есть темы и вопросы" eval 'code_is 200 && has "\"topics\":" && has "\"wrong_pct\":"'
ok "в отчёте все $TOTAL вопросов" has "\"n\":$TOTAL,"
echo "    ${BODY:0:300}…"

if [ -z "$FAST" ]; then
	echo "8. Таймер: ответ через 17 секунд не принимают"
	call POST /api/room/create '{"questions":1}'
	R2=$(field room)
	K2=$(field host_key)
	call POST /api/room/join "{\"room\":\"$R2\",\"player\":\"Медленный\"}"
	T3=$(field token)
	call POST /api/room/start "{\"room\":\"$R2\",\"host_key\":\"$K2\"}"
	echo "    ждём 17 секунд…"
	sleep 17
	call POST /api/room/answer "{\"room\":\"$R2\",\"token\":\"$T3\",\"n\":1,\"pick\":0}"
	ok "опоздал: 409" code_is 409
	call GET "/api/room/state?room=$R2"
	ok "вопрос закрылся сам: reveal" has '"phase":"reveal"'
fi

echo
echo "Итог: прошло $pass, не прошло $fail"
[ "$fail" = 0 ]
