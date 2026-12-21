// Invalidate the selectable rows synchronously. Debounce only the next load.
export function bindSearchInput(input, { delay, reset, load, pick, move, active }) {
  let generation = 0;
  let timer;
  const invalidate = () => {
    clearTimeout(timer);
    generation++;
    reset();
  };
  const start = () => {
    const revision = generation;
    const query = input.value.trim();
    const current = () => revision === generation && active() && input.value.trim() === query;
    if (current()) void load(query, current);
  };
  input.oninput = () => {
    invalidate();
    timer = setTimeout(start, delay);
  };
  input.onkeydown = event => {
    if (event.isComposing || !active()) return;
    if (event.key === 'Enter') {
      event.preventDefault();
      pick();
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      move(event.key === 'ArrowDown' ? 1 : -1);
    }
  };
  return {start, stop:invalidate};
}
