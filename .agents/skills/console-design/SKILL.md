---
name: console-design
description: "Use before and after any change to what a person sees in the Tollarch console: a new or moved button, filter, column, label, panel, page or empty state. Decides whether a control belongs on the page, checks the page as a whole, and proves that a first-time reader understands it. Not for changes of the backend or of tests alone."
---

# Console design check

A control can work, pass every test and still make its page worse. This check looks at the page, not at the control. Rules for components and tokens stay in [DESIGN.md](../../../DESIGN.md).

## 1. Before you write code

Open the page with the demo data at 1440 and 375 px. Write one sentence: who is here, and what do they decide?

An issue can name a control, for example "add a video filter". Take the need from it and choose the control yourself. Then answer for each new or moved control:

| Question | When the answer is weak |
| --- | --- |
| Which decision does it serve, and how often on this page? | Rare: details of the record, or the guide |
| Is the fact already visible in the rows or one click away? | Yes: no control |
| What are its siblings? A filter for video has image, audio, documents, tools and reasoning beside it. | Only one of them: put all into one control, or add none |
| Is it an action, a filter, a setting, a link or a fact, and does it look like the others of its kind in DESIGN.md 3? | It looks like another kind: use the shared component |
| What does a phone show? | The control without the fact it is about: show the fact first |
| What does the page lose without it? | Nothing that anybody misses: leave it out |

Open three comparable products and note address, date and what they do. Memory is not evidence.

Prefer removing to folding away, and folding away to adding.

## 2. After you have built it

Take pictures of the whole page, not of the control: 1440 px light and 375 px dark, before and after.

**Cold read.** Give the pictures alone to a person or an agent who has read neither the issue nor the change. Ask:

1. What is this page for?
2. Name every control and say what happens when you use it.
3. What looks out of place, incomplete, repeated, or more important than it is?

The author does not answer for the reader. A wrong or unsure answer is a fault of the page: change the page, not the explanation, and ask another reader.

## 3. In the pull request

Fill in `## Design check`: the controls that are new or moved with the reason for each, and who read which pictures, what they misunderstood and what changed. `scripts/check_pr_visual_evidence.sh` refuses a change of pages or components without it.

## What went wrong before

**Models & limits** had a button **Video input** beside the search box (#537, removed in #746). The issue asked for a filter, the code built it, and the reviews tested that it worked. Nobody asked why one of seven capabilities had a button and the other six had none, or noticed that a phone showed the button but no capability of any model. The maintainer saw it at a glance. The first cold read then found the same mistake again on that page: a link **Use in client** in two of ten equal rows, and seven icons that nobody could name.
