package html

// searchTag is the custom element a window's open search field is in on html,
// which the page defines with searchHelper. The field is the `<input
// type=search>` the window's override writes inside it; the element focuses it
// as it is connected -- the button opening it having just put it there -- and
// hears its keys: Enter dispatches `submit`, which the override answers with
// `@search`, and Escape dispatches `close`, which it answers with
// `searching = false`.
const searchTag = "sngl-search"

// searchHelper defines searchTag. The field is focused as the element
// connects, or a microtask after where a script appends it before its
// children. A key an input method is composing with is the input
// method's, and Escape is prevented so the browser does not first clear the
// field it is closing.
const searchHelper = `if (!customElements.get("sngl-search")) customElements.define("sngl-search", class extends HTMLElement {
  connectedCallback() {
    this._key = (e) => {
      if (e.isComposing || e.keyCode === 229) return;
      if (e.key === "Enter") {
        e.preventDefault();
        this.dispatchEvent(new Event("submit"));
      } else if (e.key === "Escape") {
        e.preventDefault();
        this.dispatchEvent(new Event("close"));
      }
    };
    this.addEventListener("keydown", this._key);
    const focus = () => {
      const f = this.querySelector("input");
      if (f && this.isConnected) f.focus();
      return !!f;
    };
    if (!focus()) queueMicrotask(focus);
  }
  disconnectedCallback() {
    this.removeEventListener("keydown", this._key);
  }
});
`
