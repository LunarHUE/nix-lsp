import type { Server } from "./servers";

// messages.ts keeps servers that have the same problem from saying so one by one.

// How long a message waits for the same one from another server.
const mergeMs = 200;

// named adds the names of folders to a message: "nixls (api, web): it stopped."
export function named(message: string, names: string[]): string {
  if (names.length === 0) {
    return message;
  }
  const list = names.join(", ");
  return /^nixls[: ]/.test(message)
    ? message.replace("nixls", () => `nixls (${list})`)
    : `${list}: ${message}`;
}

// Merger shows the same message of several servers once.
export class Merger {
  private readonly open = new Map<string, Server[]>();

  // show calls say with the message and the names of the folders in it. While say
  // runs, the same message from another server only joins. It returns the servers that
  // had the message, or none if this one joined.
  async show(message: string, server: Server, say: (text: string) => void | Promise<void>): Promise<Server[]> {
    const others = this.open.get(message);
    if (others && !others.includes(server)) {
      others.push(server);
      return [];
    }
    const group = [server];
    this.open.set(message, group);
    try {
      if (server.name) {
        await new Promise((resolve) => setTimeout(resolve, mergeMs));
      }
      // The server of the only folder has no name, and then the others alone would mislead.
      const names = group.map(({ name }) => name ?? "");
      await say(named(message, names.every(Boolean) ? names.sort() : []));
    } finally {
      if (this.open.get(message) === group) {
        this.open.delete(message);
      }
    }
    return group;
  }
}
