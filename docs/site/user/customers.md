# Customers (resellers)

The Customers page is available to accounts the server administrator has made resellers. It manages the customer accounts attached to your reseller account. When your own account has no domains, the dashboard points you to Customers.

## Your plan

The account, disk, and bandwidth figures show allocations from each customer's package, not live usage. The panel prevents assigning a package when its limits would exceed your reseller totals. Packages with unlimited disk or bandwidth cannot be assigned to customers.

## Manage accounts

Create a customer with an email, optional username, password, name, and an allowed package. In each row, the main action is a button and the other actions are in the "…" menu. You can change the package, edit the customer's name, reset their password or two-factor authentication, suspend or unsuspend the account, and delete it. A reset password is shown once; copy it before closing the dialog.

## Your packages

The **Packages** tab holds packages you make yourself. You can put a customer on one of them the same way as on an allowed package: the package list shows **Allowed packages** and **My packages**.

Each package is made from one of your allowed packages, its base. You choose the base when you create the package and cannot change it later. A new package starts with the base's values. You can lower them, never raise them above the base:

| Setting | Rule |
|---|---|
| Disk, bandwidth | At most the base's value. Always a real limit: 0 is refused. |
| Domains, mailboxes, databases, database users | At most the base's value. 0 means unlimited, and is allowed only when the base is unlimited. When the base is unlimited you can set any value. |
| FTP accounts | At most the base's value. 0 means FTP is not included. When the base has no FTP, it stays 0. |
| SSH access, Git deploy, Composer | You can only switch them off. When the base has one off, it stays off. |

Everything else (CPU, memory, PHP settings and so on) comes from the base and is not yours to change.

When the administrator lowers or switches off something in the base package, your packages made from it are lowered with it automatically.

You can have at most 20 packages. A package cannot be deleted while customers are on it: move them to another package first. Raising a package's disk or bandwidth is refused when its customers would then take more than your own disk or bandwidth allowance.

## Log in as a customer

Choose the **Log in as** main action button to act as a customer. A banner remains visible while you act as them; **Exit** returns to Customers. The session ends automatically after 60 minutes. Suspended accounts cannot be entered. The account's PHP limits still apply while you are acting as that customer. While you act as a customer you cannot create or revoke its API tokens, add or remove its SSH keys, or change its email address. A reseller cannot change, reset or re-plan an account the server administrator suspended.

When a customer is attached to or detached from a reseller, all of its API tokens are revoked and the customer gets a notice.

## Administrator-only actions

Only the server administrator can lift an administrator suspension or change a customer's email address.
