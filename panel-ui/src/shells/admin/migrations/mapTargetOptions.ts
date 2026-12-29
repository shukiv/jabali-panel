export type MapTargetUser = { id: string; username: string; is_admin?: boolean };

// Accounts a migrated source account can be mapped to. A panel administrator
// hosts no sites, so it is never offered (the server refuses it as well).
export function mapTargetOptions(users: MapTargetUser[] | undefined) {
  return [
    { label: "→ Create new user", value: "" },
    ...(users ?? [])
      .filter((u) => !u.is_admin)
      .map((u) => ({ label: `→ Map to ${u.username}`, value: u.id })),
  ];
}
