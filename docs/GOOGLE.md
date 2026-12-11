# Connecting Google

Kaya reaches Gmail, Calendar and Drive through an OAuth client of your own, in your own Google
Cloud project. Nothing goes through anyone else's app, and no account is named in Kaya's settings:
you pick the account on Google's own screen when you connect.

This is done once and takes about ten minutes. Google renames these screens from time to time; the
names below are the ones in use in December 2026.

## 1. Make the OAuth client

1. Open <https://console.cloud.google.com>, signed in with the Google account that should own the
   project (any of yours; it does not have to be the one Kaya will read).
2. **Create a project**: the project picker at the top → *New project* → name it `Kaya` → *Create*,
   then select it.
3. **Turn on the APIs** Kaya will use: *APIs & Services → Library*, and enable each of
   *Gmail API*, *Google Calendar API*, *Google Drive API* and *Google Sheets API*.
4. **Set up the consent screen**: *APIs & Services → OAuth consent screen* (it opens *Google Auth
   Platform*) → *Get started*. App name `Kaya`, your email for support, audience **External**
   (Internal is only for company accounts), your email as the contact → *Create*.
5. **Finish the Branding page**, which Google wants before it lets you publish: under *Developer
   contact information* add your email (type it, press Enter); *Application home page*
   `https://github.com/dhananjay6561/kaya` (or your own fork or site); *Application privacy policy
   link* `https://github.com/dhananjay6561/kaya/blob/main/docs/PRIVACY.md`; under *Authorized
   domains* add `github.com` if it asks. Leave the logo empty: a logo makes Google ask for
   verification. *Save*.
6. **Publish it**: *Audience → Publish app*, so it says **In production**. While it says *Testing*,
   every login expires after 7 days. Publishing needs no review for your own use; Google shows a
   one-time "Google hasn't verified this app" screen when you connect an account for mail or
   calendar, where you choose *Advanced → Go to Kaya*.
7. **Create the client**: *Clients → Create client* → application type **Desktop app** → name it
   `Kaya` → *Create*. Copy the **Client ID** and the **Client secret**.

## 2. Tell Kaya

In `.env`:

```sh
GOOGLE_CLIENT_ID=...apps.googleusercontent.com
GOOGLE_CLIENT_SECRET=...
GOOGLE_TOKEN_KEY=   # openssl rand -hex 32
```

Then `make up`. `/status` now has a line `Google: not connected (ask me to connect it).`

`GOOGLE_TOKEN_KEY` seals the refresh tokens in the database. Keep it with your other secrets: if it
is lost or changed, the accounts only need connecting again.

## 3. Connect an account

Ask Kaya in your own chat, in any words: "google connect kar do". She sends a login link as a
message of its own, which works once, for 10 minutes. Code writes that message: the link is never
shown to the model and is no part of the conversation Kaya remembers.

- **On the computer Kaya runs on:** open the link, pick the account, allow access. The last page
  says "Google connected: you@gmail.com", and Kaya says the same in your chat. This needs core's
  port published to that computer's own `127.0.0.1`, which `compose.mac.yml` does; where it is
  not published, use the phone way below from any device.
- **On your phone:** Google's last step goes to `http://127.0.0.1:...`, which is the computer Kaya
  runs on, so on a phone that page does not load. Copy its address from the browser's address bar
  and send it to Kaya as a message (with or without other words around it); she finishes the
  connection from it. That message is handled by code alone: no language model is asked about it
  and it never becomes part of the conversation she remembers. By then the code in it is spent
  and useless. Like any message in your chat it stays in your database and search index.

Saying no on Google's screen spends the link; ask for a new one to try again. Kaya only messages
you about links she made herself, so a made-up callback address tells you nothing.

You can connect more than one account by asking again. "Which Google account is connected?" lists
them, and "disconnect google" removes one after your yes and gives the access up at Google too.

If Google ever takes the access away (you removed Kaya at
<https://myaccount.google.com/permissions>, or changed your password), `/status` says the account
must be connected again, and asking Kaya to connect does that.

## What Kaya asks Google for

Only what the Google tools built so far need, all on one Google screen:

| Permission | Why |
|---|---|
| Your email address | To tell you which account is connected |
| View events on all your calendars | To answer what is on your calendar and whether you are free |
| See, create, change and delete events on calendars you own | To add an event after your yes. Kaya only ever adds; Google has no narrower permission for that, and this one cannot touch calendars others share with you |
| See the list of your calendars | To read every calendar you keep shown, not only your main one |
| View your email messages and settings | To find and read a mail when you ask. Kaya reads who a mail is from and to, where it asks for answers to go, Google's check of the sender, its subject and its text; a file attached to it only when you ask about that file, read on your own machine |
| Send email on your behalf | To send a mail after your yes, which shows you all of it and who it really goes to. This permission can only send: it cannot read, change or delete anything. It is asked for only when sending for you is on (`SENDS_PER_HOUR`) |
| See, edit, create and delete only the specific Google Drive files you use with this app | To put a file you sent Kaya into your Drive after your yes, and to share one of those files by link after another yes, and to make a new spreadsheet after your yes. Kaya cannot open or change any other file in your Drive with this one |
| See, edit, create and delete all your Google Sheets spreadsheets | To read any of your sheets when you ask, and to change one only after your yes, which shows you the exact change: a row's cells before and after, a row to add, a summary or chart to add. Values someone else wrote go in as plain text, never as a formula |
| See information about your Google Drive files | To find a spreadsheet by its name. It shows file names and dates, never what is in a file |

If you connected before a tool existed, Kaya
asks you to connect once more when you first use it. With calendar access Google shows a "Google
hasn't verified this app" screen, because the app is your own and unreviewed: choose *Advanced →
Go to Kaya*, and keep the boxes ticked.
