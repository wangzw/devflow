const project = new URLSearchParams(window.location.search).get("project") || "";
const backLinkNode = document.getElementById("back-link");

if (backLinkNode !== null) {
  const href = project === "" ? "/" : `/?project=${encodeURIComponent(project)}`;
  if (backLinkNode.getAttribute("href") !== href) {
    backLinkNode.setAttribute("href", href);
  }
}
