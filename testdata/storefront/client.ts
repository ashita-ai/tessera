export async function listBooks() {
  const response = await fetch("/books")
  if (!response.ok) throw new Error(`Catalog returned ${response.status}`)
  return response.json() as Promise<Array<{ title: string }>>
}
