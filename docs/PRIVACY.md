# Privacy

Kaya is software you run yourself, on your own computer. There is no Kaya company and no Kaya
server: each person who runs Kaya is its only user, and their data stays on their machine. This
page says what a running Kaya does with data, and with Google data in particular.

## Who has your data

Only you. Kaya's database, your WhatsApp session and every file it keeps live on the computer you
run it on. Nothing is sent to the authors of Kaya, and Kaya has no analytics, ads or tracking.

Files you receive (PDFs, Word files, scans and photos of papers) are read on that computer, by a
service with no internet. Their text is kept there; masked pieces of it go to the embeddings
provider to make it searchable, and the parts that answer a question go to the language model with
private details hidden, as your chats do.

## Google data

When you connect a Google account, you do it through an OAuth client you made yourself in your own
Google Cloud project (see [GOOGLE.md](GOOGLE.md)), on Google's own screen.

- **What Kaya asks for:** only what the Google features built so far need: your account's email
  address, so Kaya can tell you which account is connected, and your calendar (to see events and
  the list of your calendars, and to add an event to a calendar you own after your yes; never to
  change a calendar someone shares with you). Of an event Kaya asks Google only for its name, place, times, kind,
  whether you made it and your own answer to it, never its description, guests or meeting link;
  of a calendar, its name and whether you keep it shown. Your mail (to find and read a mail
  when you ask, and to send one after your yes): of a mail Kaya reads who it is from and to,
  where it asks for answers to go, Google's own verdict on whether the sender is real, whether it
  is unread or one you sent, its subject, its first words and its text; a link anywhere in it is
  shown to the model by its site only, never whole, since a link in a mail can be a password
  reset; an attached file is named, and opened only when you ask about it, to read its text on your
  computer as with the files in your chats. Your spreadsheets (all of them, read and write:
  your choice for a personal assistant), found by name through the names of your Drive files:
  Kaya reads a sheet when you ask about it, and changes one only after your yes, which shows the
  exact change; nothing it writes from someone else's words can run as a formula. Your Drive, in the narrowest form
  Google has: Kaya can add a file and can see, list and share only the files it added itself,
  never anything else in your Drive. A file goes there only when you sent it to your own chat
  and said yes to the upload, and it is private to you until you say yes to opening it to its
  link.
- **What is stored:** the account's address and Google's id for it, the permissions granted, and a
  refresh token, encrypted (AES-256-GCM) in your own database with a key that only you hold.
  Access tokens are kept in memory only. Kaya's answers are kept like the rest of your
  conversation with it, so an answer that mentions something from your Google account (an event's
  name, say) is stored in your database with it, as is an action waiting for your yes.
- **How it is used:** to do what you ask Kaya in your own chat, such as reading your calendar to
  answer "am I free on Saturday?". Anything that changes something in your Google account happens
  only after you say yes.
- **Who else sees it:** the services you configured, and no one else.
  - *The language model provider* (for example Groq) gets the parts Kaya needs to answer you.
    Phone numbers, emails, codes and similar details are hidden first; names, titles and places
    are not, and neither is anything the hiding does not recognise, such as a password written
    as a plain word in a mail. Because Kaya remembers your conversation, an answer that mentioned Google data can be
    sent to that provider again later, as part of the conversation or when Kaya learns facts
    about you from it.
  - *The embeddings provider* (for example Voyage), if you use one for search, gets your chats to
    index them, your conversation with Kaya included.
  - *Search engines* get only the words of a web search. Kaya does not search the web in a
    message that read your calendar, tasks, mail or chats.
  
  Google data is never sold and never used for advertising.
- **How to take it back:** tell Kaya "disconnect google", which deletes the stored token and gives
  the access up at Google, or remove Kaya at <https://myaccount.google.com/permissions>. Deleting
  Kaya's database deletes everything it stored.

## Questions

Open an issue at <https://github.com/dhananjay6561/kaya/issues>.
