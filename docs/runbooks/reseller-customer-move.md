# Moving a customer between owners

When to use: a customer account is attached to a reseller, detached from one, or
moved to another owner (`jabali reseller attach`, `jabali reseller detach`, or
**Attach accounts** / **Detach** on the user page).

## Symptom

An account changed owner and you need to be sure the new owner starts clean. A
reseller can use **Log in as** on its customers, and the panel does not record
who created what inside that session.

## Diagnosis

The move itself revokes every API token of the account and sends the customer a
notice. It cannot know which other credentials a "log in as" session added.
List them for the account:

1. SSH keys: the account's **SSH Keys** page.
2. FTP accounts: the account's **FTP Accounts** page.
3. Cron jobs: the account's **Cron Jobs** page.

## Fix

1. Review each SSH key, FTP account and cron job. Remove any the customer does
   not recognise.
2. Ask the customer to review them too, and to create new API tokens in
   **API Tokens**.

No panel code does this for you: the panel cannot tell who added a credential.

## Verification

The API tokens page of the account lists only revoked tokens, and the SSH keys,
FTP accounts and cron jobs left are ones the customer confirms.
