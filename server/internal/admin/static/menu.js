// Keep one row menu open at a time; close it on an outside click or Escape.
const menus = document.querySelectorAll("details.menu");

function closeMenus(except) {
  for (const m of menus) if (m !== except) m.open = false;
}

for (const m of menus) {
  m.addEventListener("toggle", () => { if (m.open) closeMenus(m); });
}

document.addEventListener("click", (e) => {
  if (!e.target.closest("details.menu")) closeMenus(null);
});

document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") closeMenus(null);
});

// [data-open=X] opens the dialog[data-dialog=X] in the same row.
document.addEventListener("click", (e) => {
  const opener = e.target.closest("[data-open]");
  if (!opener) return;
  const row = opener.closest(".site");
  const dialog = row && row.querySelector(`dialog[data-dialog="${opener.dataset.open}"]`);
  if (!dialog) return;
  closeMenus(null);
  dialog.showModal();
});

for (const dialog of document.querySelectorAll("dialog.modal")) {
  const form = dialog.querySelector("form");
  dialog.addEventListener("click", (e) => {
    // Backdrop click: the target is the dialog itself.
    if (e.target === dialog || e.target.closest("[data-close]")) dialog.close();
  });
  dialog.addEventListener("close", () => form.reset());
}

for (const area of document.querySelectorAll("[data-count]")) {
  const out = area.parentElement.querySelector(".count");
  const update = () => { out.textContent = `${area.value.length} / ${area.maxLength}`; };
  // The server takes one line only: block Enter, turn pasted line breaks into spaces.
  area.addEventListener("keydown", (e) => { if (e.key === "Enter") e.preventDefault(); });
  area.addEventListener("input", () => {
    if (/[\r\n]/.test(area.value)) {
      const at = area.selectionStart;
      area.value = area.value.replace(/\r\n|[\r\n]/g, " ");
      area.setSelectionRange(at, at);
    }
    update();
  });
  area.form.addEventListener("reset", () => setTimeout(update));
  update();
}
