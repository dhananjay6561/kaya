# Privacy

Kaya is software you run yourself, on your own computer. There is no Kaya company and no Kaya
server: each person who runs Kaya is its only user, and their data stays on their machine. This
page says what a running Kaya does with data, and with Google data in particular.

## Who has your data

Only you. Kaya's database, your WhatsApp session and every file it keeps live on the computer you
run it on. Nothing is sent to the authors of Kaya, and Kaya has no analytics, ads or tracking.

## Google data

When you connect a Google account, you do it through an OAuth client you made yourself in your own
Google Cloud project (see [GOOGLE.md](GOOGLE.md)), on Google's own screen.

- **What Kaya asks for:** only what the Google features you use need. Today that is your account's
  email address, so Kaya can tell you which account is connected. Calendar, Gmail and Drive
  features each ask for their own permission when they arrive, read-only where reading is all
  they do.
- **What is stored:** the account's address and Google's id for it, the permissions granted, and a
  refresh token, encrypted (AES-256-GCM) in your own database with a key that only you hold.
  Access tokens are kept in memory only.
- **How it is used:** to do what you ask Kaya in your own chat, such as reading your calendar to
  answer "am I free on Saturday?". Anything that changes something in your Google account happens
  only after you say yes.
- **Who else sees it:** to answer a question, Kaya sends the parts it needs to the language model
  provider you configured (for example Groq), with phone numbers, emails, codes and similar
  details hidden first. It is sent for that answer only. Google data is never sold, never used for
  advertising, and never shared with anyone else.
- **How to take it back:** tell Kaya "disconnect google", which deletes the stored token and gives
  the access up at Google, or remove Kaya at <https://myaccount.google.com/permissions>. Deleting
  Kaya's database deletes everything it stored.

Kaya's use of information received from Google APIs follows the
[Google API Services User Data Policy](https://developers.google.com/terms/api-services-user-data-policy),
including its Limited Use requirements.

## Questions

Open an issue at <https://github.com/dhananjay6561/kaya/issues>.
