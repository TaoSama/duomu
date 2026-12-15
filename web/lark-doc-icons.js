// Feishu document artwork from the public Feishu Docs static assets.
(() => {
  const page = "M2.5 2.5a1 1 0 0 1 1-1h12.865a5.24 5.24 0 0 1 3.631 1.447A4.848 4.848 0 0 1 21.5 6.441V21.5a1 1 0 0 1-1 1H7.635a5.24 5.24 0 0 1-3.63-1.447A4.849 4.849 0 0 1 2.5 17.559V2.5Z";
  const icons = {
    docx: `<path d="${page}" fill="#3370FF"/>
      <path d="M7 8.7a.7.7 0 0 1 .7-.7h8.6a.7.7 0 1 1 0 1.4H7.7a.7.7 0 0 1-.7-.7Zm0 3.4a.7.7 0 0 1 .7-.7h8.6a.7.7 0 1 1 0 1.4H7.7a.7.7 0 0 1-.7-.7Zm0 3.4a.7.7 0 0 1 .7-.7h4.6a.7.7 0 1 1 0 1.4H7.7a.7.7 0 0 1-.7-.7Z" fill="#fff"/>`,
    sheet: `<path d="${page}" fill="#32D10A"/>
      <path d="M6.75 6.75h8.114a2.386 2.386 0 0 1 2.386 2.386v8.114H9.136a2.386 2.386 0 0 1-2.386-2.386V6.75Zm5.927 1.432v3.102h3.141V9.136a.955.955 0 0 0-.954-.954h-2.187Zm-1.432 0H8.182v3.102h3.063V8.182Zm-3.063 4.534v2.148c0 .527.427.954.954.954h2.109v-3.102H8.182Zm4.495 3.102h3.141v-3.102h-3.141v3.102Z" fill="#fff"/>`,
    bitable: `<path d="${page}" fill="#A45EEB"/>
      <path d="M7.5 7a1 1 0 0 0 0 2h1a1 1 0 1 0 0-2h-1Zm5 0a1 1 0 1 0 0 2h4a1 1 0 1 0 0-2h-4Zm-5 4a1 1 0 1 0 0 2h1a1 1 0 1 0 0-2h-1Zm5 0a1 1 0 1 0 0 2h4a1 1 0 1 0 0-2h-4Zm-6 5a1 1 0 0 1 1-1h1a1 1 0 1 1 0 2h-1a1 1 0 0 1-1-1Zm5 0a1 1 0 0 1 1-1h4a1 1 0 1 1 0 2h-4a1 1 0 0 1-1-1Z" fill="#fff"/>`,
    mindnote: `<path d="${page}" fill="#0CAFEB"/>
      <path d="M12.49 15.568a2.3 2.3 0 0 1-1.993-1.153l-1.598-2.78a.7.7 0 0 0-.607-.35H6.8a.7.7 0 1 0 0 1.4h1.087l1.396 2.428a3.7 3.7 0 0 0 3.208 1.855h3.764a.7.7 0 1 0 0-1.4h-3.764Z" fill="#fff"/>
      <path d="M12.49 8.4a2.3 2.3 0 0 0-1.993 1.153l-1.598 2.78a.7.7 0 0 1-.607.35l-1.492.001a.7.7 0 1 1 0-1.4h1.087l1.396-2.429A3.7 3.7 0 0 1 12.491 7h3.764a.7.7 0 1 1 0 1.4h-3.764Zm-.537 3.584a.7.7 0 0 1 .7-.7h3.6a.7.7 0 1 1 0 1.4h-3.6a.7.7 0 0 1-.7-.7Z" fill="#fff"/>`,
    slides: `<path d="M3 3a2 2 0 0 1 2-2h9.586a1 1 0 0 1 .707.293l5.414 5.414a1 1 0 0 1 .293.707V21a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V3Z" fill="#F80"/>
      <path opacity=".5" d="M15 1.483a.2.2 0 0 1 .341-.142L20.66 6.66a.2.2 0 0 1-.142.341H17a2 2 0 0 1-2-2V1.483Z" fill="#DE7802"/>
      <path d="M16.363 9.636H7.636a.273.273 0 0 0-.272.273v8.182c0 .15.122.272.272.272h8.727a.272.272 0 0 0 .273-.272V9.909a.273.273 0 0 0-.273-.273Zm-7.909 1.91h7.091v4.908h-7.09v-4.909Z" fill="#fff"/>`,
    file: `<path d="M5.818 2A1.818 1.818 0 0 0 4 3.818v16.364C4 21.186 4.814 22 5.818 22h12.364A1.818 1.818 0 0 0 20 20.182V5.924c0-.475-.186-.931-.518-1.27l-2.058-2.107a1.818 1.818 0 0 0-1.3-.547H5.818Z" fill="#616AE5"/>
      <rect x="8" y="10" width="8" height="1.5" rx=".6" fill="#fff"/>
      <rect x="8" y="15" width="5" height="1.5" rx=".6" fill="#fff"/>`,
    wiki: `<path d="M2.5 2.5a1 1 0 0 1 1-1h13a5 5 0 0 1 5 5v15a1 1 0 0 1-1 1H7.635a5.24 5.24 0 0 1-3.63-1.447A4.849 4.849 0 0 1 2.5 17.559V2.5Z" fill="#3370FF"/>
      <path d="M2.5 7H13a3.5 3.5 0 0 1 3.5 3.5v12h-9a5 5 0 0 1-5-5V7Z" fill="#14C0FF"/>
      <path d="M2.5 12.5h7a2 2 0 0 1 2 2v8h-4a5 5 0 0 1-5-5v-5Z" fill="#93E55E"/>`,
    board: `<path d="M11.293 2.293a1 1 0 0 1 1.414 0l6 6-1.414 1.414L12 4.414 6.707 9.707 5.293 8.293l6-6Z" fill="#14C0FF"/>
      <rect x="2" y="7" width="20" height="15" rx="2" fill="#3370FF"/>
      <path d="M7 11a1 1 0 1 0 0 2h10a1 1 0 1 0 0-2H7Zm0 4a1 1 0 1 0 0 2h6a1 1 0 1 0 0-2H7Z" fill="#fff"/>`,
  };

  const aliases = { doc: "docx", docs: "docx", sheets: "sheet", base: "bitable", mindnotes: "mindnote", pages: "docx" };
  const kindOf = (type) => Object.hasOwn(aliases, type) ? aliases[type] : type;

  function svg(type) {
    const kind = kindOf(type);
    const name = Object.hasOwn(icons, kind) ? kind : "docx";
    return `<svg class="lark-doc-icon" data-doc-icon="${name}" viewBox="0 0 24 24" aria-hidden="true">${icons[name]}</svg>`;
  }

  window.duomuLarkDocIcons = { svg };
})();
