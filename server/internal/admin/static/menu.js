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
