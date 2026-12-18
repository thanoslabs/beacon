// Between the API's instants and the inputs of a form, which hold a time on
// the device's clock.

const pad = (n: number) => String(n).padStart(2, "0");

/** datetime-local gives a time on the device's clock; the API takes an instant. */
export function toInstant(local: string): string | undefined {
  if (local === "") {
    return undefined;
  }
  const date = new Date(local);
  return Number.isNaN(date.getTime()) ? undefined : date.toISOString();
}

/** An instant as datetime-local writes it, to the minute. */
export function toLocal(instant: string): string {
  const date = new Date(instant);
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}
