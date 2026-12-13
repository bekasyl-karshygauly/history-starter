// Общие функции для всех страниц.

// Имя игрока хранится в браузере. Пароля нет: это стартер, а не готовый вход.
function playerName() {
  return localStorage.getItem('player.name') || '';
}

// Если имени нет, отправляем на главную, где его спрашивают.
function requireName() {
  if (!playerName()) location.href = '/games.html';
  const tag = document.getElementById('who');
  if (tag) tag.textContent = playerName();
}

// GET-запрос к серверу, ответ в JSON.
async function getJSON(url) {
  const res = await fetch(url);
  if (!res.ok) throw httpError(res.status, await res.text());
  return res.json();
}

// httpError — ошибка с кодом ответа сервера (404, 409, …).
function httpError(status, text) {
  const e = new Error(text);
  e.status = status;
  return e;
}

// offline: сервер не ответил вообще (выключен, перезапускается, пропала сеть) или упал (5xx).
// В этом случае игру не бросаем, а повторяем запрос через секунду.
function offline(e) {
  return !e.status || e.status >= 500;
}

// POST-запрос с JSON в теле.
async function postJSON(url, body) {
  const res = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw httpError(res.status, await res.text());
  return res.json();
}
