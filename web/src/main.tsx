import "@fontsource-variable/hanken-grotesk";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { Gate } from "./SignIn";
import "./style.css";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <Gate><App /></Gate>
  </StrictMode>,
);
