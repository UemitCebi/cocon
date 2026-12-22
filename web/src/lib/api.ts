import createClient from "openapi-fetch";
import type { paths, components } from "./schema";
export type Model = components["schemas"];
export const key = "cocon.token";
export const api = createClient<paths>({
  baseUrl: location.origin,
  redirect: "error",
  cache: "no-store",
});
api.use({
  onRequest({ request, schemaPath }) {
    const token = sessionStorage.getItem(key);
    if (token && schemaPath != "/v1/auth/login")
      request.headers.set("Authorization", "Bearer " + token);
  },
  onResponse({ request, response }) {
    const token = sessionStorage.getItem(key);
    if (
      response.status === 401 &&
      token &&
      request.headers.get("Authorization") === "Bearer " + token
    )
      clearSession();
  },
});
export function clearSession() {
  sessionStorage.removeItem(key);
  sessionStorage.removeItem("cocon.project");
  location.reload();
}
export async function result<T>(
  call: Promise<{ response: Response; data?: T; error?: unknown }>,
) {
  const { response, data, error } = await call;
  if (!response.ok)
    throw Error(
      (error as { message?: string })?.message || "HTTP " + response.status,
    );
  return data as T;
}
