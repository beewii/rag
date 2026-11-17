// Selection of every row of a table at once. A checkbox in the head of a
// table, marked data-select-all with the name of the row checkboxes, checks
// or clears every one of them and shows whether all, some or none are
// checked. It is rendered hidden and shown here: without this script, rows
// are still selected one by one.
(function () {
  "use strict";

  const HEADER = 'input[type="checkbox"][data-select-all]';

  function rowsOf(header) {
    const table = header.closest("table");
    if (!table) return [];
    return Array.from(table.querySelectorAll('tbody input[type="checkbox"]')).filter(
      (row) => row.name === header.dataset.selectAll && !row.disabled,
    );
  }

  function refresh(header) {
    const rows = rowsOf(header);
    const checked = rows.filter((row) => row.checked).length;
    header.checked = rows.length > 0 && checked === rows.length;
    header.indeterminate = checked > 0 && checked < rows.length;
  }

  function setup(root) {
    for (const header of root.querySelectorAll(HEADER)) {
      header.hidden = false;
      refresh(header);
    }
  }

  document.addEventListener("change", (event) => {
    const target = event.target;
    if (!(target instanceof HTMLInputElement) || target.type !== "checkbox") return;
    if (target.matches(HEADER)) {
      for (const row of rowsOf(target)) row.checked = target.checked;
      target.indeterminate = false;
      return;
    }
    const table = target.closest("table");
    const header = table && table.querySelector(HEADER);
    if (header && target.name === header.dataset.selectAll) refresh(header);
  });

  setup(document);
  // Boosted navigation swaps the body without running this script again, and
  // a page restored from the history cache keeps the checks of its rows.
  document.addEventListener("htmx:load", (event) => setup(event.target));
  window.addEventListener("pageshow", () => setup(document));
})();
