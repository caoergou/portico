// Tests look for the English texts, also on a computer with another language.
// A test about the choice of the language sets navigator or the saved one itself.
Object.defineProperty(navigator, "languages", { value: ["en-US"], configurable: true })
