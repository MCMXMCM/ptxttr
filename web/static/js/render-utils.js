export function escapeHTML(value) {
  return String(value || "").replace(/[&<>"']/g, (ch) => ({
    "&": "&amp;",
    "<": "&lt;",
    ">": "&gt;",
    '"': "&quot;",
    "'": "&#39;",
  })[ch]);
}

export function createElement(tagName, { className = "", text = null, attrs = null, dataset = null } = {}) {
  const node = document.createElement(tagName);
  if (className) node.className = className;
  if (text != null) node.textContent = String(text);
  if (attrs && typeof attrs === "object") {
    Object.entries(attrs).forEach(([key, value]) => {
      if (value == null) return;
      node.setAttribute(key, String(value));
    });
  }
  if (dataset && typeof dataset === "object") {
    Object.entries(dataset).forEach(([key, value]) => {
      if (value == null) return;
      node.dataset[key] = String(value);
    });
  }
  return node;
}

export function createLink(href, text, { className = "", attrs = null, dataset = null } = {}) {
  return createElement("a", {
    className,
    text,
    attrs: { href, ...(attrs || {}) },
    dataset,
  });
}

export function trustedHTMLFragment(html) {
  const template = document.createElement("template");
  template.innerHTML = String(html || "").trim();
  return template.content;
}

function normalizeAvatarURL(value) {
  const raw = String(value || "").trim();
  if (!raw || raw.startsWith("data:") || raw.startsWith("blob:")) return raw;
  try {
    return new URL(raw, window.location.origin).href;
  } catch {
    return "";
  }
}

export function setAvatarImageSource(img, avatarURL, { retryURL = undefined } = {}) {
  if (!(img instanceof HTMLImageElement)) return;
  const width = Number(img.getAttribute("width")) || img.clientWidth || img.naturalWidth || 0;
  const height = Number(img.getAttribute("height")) || img.clientHeight || img.naturalHeight || width || 0;
  if (width > 0 && !img.getAttribute("width")) img.setAttribute("width", `${width}`);
  if (height > 0 && !img.getAttribute("height")) img.setAttribute("height", `${height}`);
  if (!img.style.aspectRatio && width > 0 && height > 0) {
    img.style.aspectRatio = `${width} / ${height}`;
  }
  if (!img.decoding) img.decoding = "async";
  if (!img.loading) img.loading = "lazy";
  const url = normalizeAvatarURL(avatarURL);
  const previousURL = img.dataset.ptxtAvatarOriginalSrc || "";
  if (previousURL !== url) delete img.dataset.ptxtAvatarRetryAttempted;
  if (retryURL !== undefined) {
    const retry = normalizeAvatarURL(retryURL);
    if (retry && retry !== url) img.dataset.ptxtAvatarRetrySrc = retry;
    else delete img.dataset.ptxtAvatarRetrySrc;
  }
  img.dataset.ptxtAvatarOriginalSrc = url;
  if (!url) {
    img.removeAttribute("src");
    return;
  }
  if (img.getAttribute("src") !== url) img.src = url;
}
