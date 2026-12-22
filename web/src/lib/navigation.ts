export function sections(role: string) {
  return role === "admin"
    ? ["Approvals", "Workflows", "Audit log"]
    : ["Workflows"];
}
