// The chats chunk (loaded by src/chat/lazyChats.ts): the navigation menu and
// switching chats, with their CSS.

import "./chats.css";
import { installMenu } from "./menu";

export { NavMenu } from "./NavMenu";
export { switchChat } from "./switch";

installMenu();
