# Embed the prompt: approve inside your app

When your app asks a customer to pay, the "X asks you to pay Y" prompt can show inside your own page,
in a small frame at the bottom corner, instead of on the phone page in another tab. It is for tests only:
with a real operator, the prompt shows on the payer's own phone and nothing is embedded.

It works like Stripe's 3-D Secure test page: Mbongo draws the prompt, your page only hosts the frame.

## 1. Your server asks for a link

Call the admin API with your workspace token (or the admin token when you run Mbongo yourself), the
number that will pay and the origin of the page that shows the frame:

```sh
curl -X POST https://mbongo.chrismoussounda.com/_mbongo/phone-links \
  -H "Authorization: Bearer $MBONGO_TOKEN" \
  -d '{"operator":"mtn","number":"242061234567","origin":"https://app.example.com"}'
```

```json
{"url": "https://mbongo.chrismoussounda.com/_mbongo/embed/…", "origin": "https://app.example.com",
 "expiresAt": "2026-11-30T09:05:00Z"}
```

- `operator` is `mtn` or `airtel`; `number` is the number as your payment request sends it
  (`242061234567` for MTN, `055000001` for Airtel).
- `origin` is `https://host[:port]`, or `http://localhost` / `http://127.0.0.1` with any port. No path.
- Keep the token on your server. The browser only gets the link.

## 2. Your page shows the frame

```html
<script src="https://mbongo.chrismoussounda.com/_mbongo/embed.js"></script>
<script>
  const prompt = Mbongo.phone(linkFromYourServer, { lang: "fr" });
</script>
```

The frame stays hidden until a payment waits, opens with the prompt (Approve, Refuse, Ignore), and hides
again once it is answered, or shows the next payment waiting. Options:

- `lang`: `en` or `fr`. Without it, the browser's language.
- `onChange(open)`: called each time the frame opens or hides.
- `appearance`: makes the frame match your page (below).

`Mbongo.phone` returns `{frame, close(), setAppearance(appearance)}`; `close()` removes the frame.

The frame shows no outcome: your app learns it as it always does, from its callback or a status call, and
tells its user in its own way.

If your page has a Content Security Policy, allow Mbongo in `script-src` and `frame-src`.

### Appearance

```js
Mbongo.phone(linkFromYourServer, {
  appearance: {
    theme: "light",
    variables: { colorPrimary: "#7c3aed", fontFamily: "Inter, sans-serif", borderRadius: "4px" },
  },
});
```

- `theme`: `light` or `dark`. Without it, the frame follows the browser.
- `colorPrimary` (the Approve button and Ignore), `colorBackground`, `colorText`: `#rgb`, `#rrggbb`,
  `rgb(…)` or `hsl(…)`.
- `fontFamily`: font names, letters, digits, spaces, commas and dashes only. The font must be one the
  browser already has: the frame loads nothing from your page.
- `borderRadius`: in `px`, for the buttons.

When your page switches theme, `prompt.setAppearance({theme: "dark", variables: {…}})` recolours the open
frame in place, with no reload: it changes the values you pass and keeps the others, and an answer keeps
the new look.

A value Mbongo cannot check is dropped and the default stays. The frame itself (`frame`) is yours to
place and size with your own CSS.

## How long a link works

A new link works for 5 minutes, the operators' approval window, so make it just before the payment
request. Each payment it shows keeps it working until that payment expires; a test number's payment
with no time limit keeps it for 24 hours at most. After that the frame answers 404: ask for a new link.

## What it shows

- Only the payments asked of that number, at that operator, made while the link works.
- With a workspace token, only those your own clients asked for: numbers are shared phones on the demo.
  With the admin token, every client's.
- No balance, no history, no SMS: the phone page still has those.

Ignore closes the prompt: the payment waits on the phone page until it expires.

## Safety

- The link is the key. It is stored as a hash, like the workspace token.
- Only a page of `origin` can frame it (`Content-Security-Policy: frame-ancestors`), and the frame talks
  to that origin only (`postMessage`); `embed.js` checks the sender of each message.
- Approve and Refuse are forms inside the frame, sent to Mbongo itself: no cookie, nothing from your page.
