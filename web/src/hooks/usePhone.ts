import { useEffect, useState } from "react";

/** The phone layout (bottom tab bar, no rail); keep in sync with the 720px queries in styles/. */
const PHONE_QUERY = "(max-width: 720px)";

/** True while the page has the phone layout. Only for what CSS cannot do: another order, other content. */
export function usePhone(): boolean {
  const [phone, setPhone] = useState(() =>
    typeof window === "undefined" ? false : window.matchMedia(PHONE_QUERY).matches,
  );
  useEffect(() => {
    const query = window.matchMedia(PHONE_QUERY);
    const sync = () => setPhone(query.matches);
    sync();
    query.addEventListener("change", sync);
    return () => query.removeEventListener("change", sync);
  }, []);
  return phone;
}
