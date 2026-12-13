// Общие функции экранов «Тарих Батла»: host.html и play.html.

// el создаёт элемент. Текст ставим через textContent: имя игрока или текст с сервера не станет кодом страницы.
function el(tag, cls, text) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  if (text !== undefined) node.textContent = text;
  return node;
}

const SHAPES = ['▲', '◆', '●', '■']; // у каждого варианта свой цвет и значок: видно и с последней парты

// options рисует варианты ответа. correct >= 0 — подсветить правильный, onPick — сделать кнопками.
function options(list, correct, onPick, picked) {
  const box = el('div', 'opts n' + list.length);
  list.forEach((text, i) => {
    const b = el(onPick ? 'button' : 'div', 'opt c' + i);
    b.append(el('span', 'shape', SHAPES[i]), el('span', 'otext', text));
    if (correct >= 0) b.classList.add(i === correct ? 'right' : 'dim');
    if (picked === i) b.classList.add('picked');
    if (onPick) b.onclick = () => onPick(i);
    box.append(b);
  });
  return box;
}

function scoreRow(place, name, score) {
  const row = el('div', 'srow');
  row.append(el('span', 'place', place), el('span', 'sname', name), el('b', '', score));
  return row;
}

// podium: первые три места. Второе слева, первое по центру и выше всех, третье справа.
function podium(players) {
  const box = el('div', 'podium');
  [[1, '🥈'], [0, '🥇'], [2, '🥉']].forEach(([i, medal]) => {
    const p = players[i];
    if (!p) return;
    const col = el('div', 'pcol p' + (i + 1));
    col.append(el('div', 'medal', medal), el('div', 'pname', p.name), el('div', 'pscore', p.score + ' очков'), el('div', 'step', String(i + 1)));
    box.append(col);
  });
  return box;
}
