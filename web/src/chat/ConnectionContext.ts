import { createContext } from "preact";
import { offlineConn, type Requests } from "../sync/actions";

/** The sync connection, for the actions that wait on the server; offline until there is one. */
export const ConnectionContext = createContext<Requests>(offlineConn);
