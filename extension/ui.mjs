export function setTheme(theme) {
  document.documentElement.dataset.theme = theme;
}

export function showStatus(node, message, error = false) {
  node.textContent = message;
  node.toggleAttribute("data-error", error);
}
