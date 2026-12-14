# Auditoría de la Quiniela NFL 2026

14 de diciembre de 2026 · Revisión 72a5163 · Chromium con Playwright · America/Mexico_City

## Verificación después de las correcciones

Se aplicaron cambios para los 13 hallazgos. El informe original y las capturas de la sección siguiente documentan la versión anterior.

- **01–04.** El formulario conserva las ediciones ante errores. Se forzó un fallo de SQLite, se reintentó con éxito y se comprobó el borrado explícito. El servidor rechazó un cambio posterior al cierre. La prueba de regresión en `handlers/picks_save_test.go` cubre además errores parciales, límites y campos omitidos.
- **05–07.** Chromium advirtió al abandonar una edición. La confirmación enfocó Revisar y Completar y Escape devolvió el foco a Enviar. El resumen de pendientes queda dentro de [Pronósticos](verificacion/picks-375.jpg).
- **08–11.** Se repitió el recorrido de 16 rutas y nueve anchos, sin detectar los recortes anteriores. Se verificaron el menú compacto, los campos de [acceso](verificacion/login-375.jpg), las pestañas de [Administración](verificacion/admin-375.jpg) y la [ficha de equipo](verificacion/after-team.jpg).
- **12–13.** Los retratos que ESPN no entrega usan un icono de respaldo. Se comprobó la pantalla de desconexión y el reintento al recuperar la red.
- La ejecución final de Go registró 139 pruebas y subpruebas aprobadas. Se usaron copias aisladas y Chromium. Quedan fuera de esta comprobación los dispositivos físicos, otros navegadores y producción.

## Auditoría original

**Corregir primero el guardado.** El participante puede recibir una confirmación y descubrir después del cierre que sigue registrado su marcador anterior. Después de asegurar la persistencia, recuperar el acceso a los controles que quedan fuera de pantalla.

Se reprodujeron 13 hallazgos en una copia local con datos de prueba. Los enlaces abren capturas originales. Los números de línea corresponden a la revisión indicada.

## Pronósticos

| Prioridad | Reproducción y resultado observado | Causa y criterio de corrección |
|---|---|---|
| 01 · Alta | Guardar 21–17. Simular un fallo de escritura al enviar 28–14. La respuesta devuelve `saved=1&missing=16`, la pantalla dice «¡Pronósticos guardados!» y muestra 1/16. SQLite conserva 21–17. [Aviso](capturas/fallo.jpg) | `handlers/picks_handler.go:495–513` omite el error al construir la respuesta. Distinguir errores, pendientes y guardados. Conservar lo editado para reintentar y probar también un fallo parcial entre dos partidos. |
| 02 · Alta | Dejar que cierre la semana antes de enviar 41–31 sobre 21–17. El bloqueo funciona y conserva 21–17, pero devuelve `saved=1&missing=0` y una confirmación verde. [Cierre](capturas/cerrado.jpg) | En `SaveAll` se omiten los juegos cerrados antes del conteo. Informar qué cambios llegaron tarde. Si ninguno se aplicó, evitar el mensaje de éxito. Probar cierre por partido y por semana. |
| 03 · Alta | Escribir 100–10, pulsar Enviar y luego Enviar como están. El campo devuelve `checkValidity() = false` y la base registra 100–10. [Captura](capturas/cien.jpg) · [Respuesta](capturas/enviado.jpg) | `templates/pages/picks.html:203–207` usa `submit()` directamente y el servidor solo exige enteros no negativos. Validar 0–99 en ambos lados. Probar límites, negativos y decimales. |
| 04 · Alta | Guardar 21–17 y reenviar el local vacío, visitante 17 y ganador local. Permanece el 21 anterior. | `db/repository.go:1244–1255` usa `COALESCE`. Diferenciar un valor omitido de un borrado explícito. Si no se admite borrar, explicarlo antes de enviar. Verificar al recargar. |
| 05 · Media | Editar un marcador, ir a Reglamento y volver a [Pronósticos](capturas/picks-375.jpg). Se pierde el cambio sin aviso. | La navegación abandona el formulario. Advertir al salir o cambiar de jornada con cambios pendientes y permitir quedarse. Tras guardar, salir sin aviso. |
| 06 · Media | En 375 px, enviar una jornada incompleta. El [aviso](capturas/fallo.jpg) se corta y desaparece en tres segundos. | `templates/layouts/base.html:670–686` trunca el texto. Permitir varias líneas, anunciar el estado y mantener visibles las incidencias pendientes. |
| 07 · Media | Abrir la confirmación de envío incompleto en móvil. El foco continúa en `mobile-submit-picks-btn` detrás del diálogo. Escape sí lo cierra. | `picks.html:849–920`. Identificar el diálogo, enfocar Revisar, contener Tab y devolver el foco al cerrar. |

Para reproducir 01, en una SQLite desechable guardar primero el resultado válido. Antes del segundo envío instalar un disparador de prueba `BEFORE INSERT ON picks` que ejecute `SELECT RAISE(ABORT,'test failure')`. Retirarlo tras la prueba. Para 02 mover los inicios al pasado en la copia. Los casos 01, 02 y 04 se verificaron mediante POST a `/picks/save-all` con sesión de jugador, inspección de SQLite y comprobación de la redirección. El 03 se ejecutó con los controles del navegador.

## Navegación y accesibilidad

| Prioridad | Reproducción y resultado observado | Causa y criterio de corrección |
|---|---|---|
| 08 · Alta | A 768 px, la página de acceso ocupa 955 px y Pronósticos llega a 1040 px con sesión. Quedan fuera registro, cuenta o salida según el rol. A 1024 px aún se recorta la salida. [Acceso](capturas/login-768.jpg) · [Sesión](capturas/picks-768.jpg) | `templates/layouts/base.html:256–403` activa la cabecera completa a 768 px. Mantener menú compacto mientras falte espacio. Verificar con nombres largos y los tres roles. |
| 09 · Alta | Abrir [Administración](capturas/admin-375.jpg) a 375 px. Recordatorios se corta y Features Beta comienza en x=404 px. | La fila interior en `templates/pages/admin.html:43–70` no se ajusta. Permitir varias filas o desplazamiento visible. Comprobar todas las pestañas de 320 a 430 px. |
| 10 · Media | En [Kansas City](capturas/teams-KC-375.jpg) a 375 px quedan fuera las temporadas 2023 y 2022. En [Pronósticos](capturas/picks-375.jpg) se corta el extremo del selector de jornada. | En `team_detail.html:38–54` compiten regreso y temporadas por la misma fila. En `picks.html:254–260` el selector no se encoge. Apilar controles y probar la temporada más antigua y la jornada de nombre más largo. |
| 11 · Media | En [acceso](capturas/login-375.jpg), [registro](capturas/register-375.jpg) y [recuperación](capturas/forgot-password-375.jpg), los seis campos dan `labels.length = 0` y usan 12 px. El botón móvil de menú carece de nombre accesible. | Vincular etiquetas mediante `for` e `id`, usar 16 px en móvil y comunicar nombre y estado expandido del menú. Pulsar la etiqueta debe enfocar el campo. |
| 12 · Baja | En Perfil, el avatar Estadio devuelve 404. En Kansas City fallan los retratos ESPN 3045353, 4039014 y 3051390. | Sustituir la URL de `profile.html:1099–1102` y mostrar iniciales o escudo ante errores. Los recursos externos pueden cambiar. |
| 13 · Media | Con el service worker activo, desconectar la red y solicitar Reglamento. La petición falla con `Failed to fetch`. | `static/sw.js` precarga el icono y el manifiesto. Para navegación sin red ofrecer una página de desconexión con reintento, sin almacenar páginas privadas ni confirmar envíos pendientes. |

## Cobertura y límites

- Se midieron 16 rutas en nueve anchos CSS de 320, 375, 390, 430, 768, 1024, 1280, 1440 y 1920 px. Las 16 respondieron HTTP 200. Se guardaron [40 capturas](capturas/) principalmente a 375 y 1440 px. Las 144 combinaciones son comprobaciones de diseño, no recorridos funcionales completos.
- Además de las pantallas enlazadas arriba se revisaron [Reglamento](capturas/rules-375.jpg), [Matriz](capturas/picks-matrix-375.jpg), [Asesor](capturas/picks-advisor-375.jpg), [Clasificación](capturas/leaderboard-375.jpg), [En vivo](capturas/live-375.jpg), [Analítica](capturas/stats-375.jpg), [Equipos](capturas/teams-375.jpg), [Comparador](capturas/teams-compare-375.jpg), [Playoffs](capturas/playoffs-375.jpg) y [Perfil](capturas/profile-375.jpg). Se comprobaron acceso por formulario, redirecciones de invitados y participantes en rutas restringidas, notificaciones y enlaces de verificación y recuperación sin token.
- En una copia aislada, `go test -count=1 -json -timeout 120s ./...` registró 137 pruebas y subpruebas aprobadas, sin fallos. La prueba de calendario se omitió al faltar la temporada en esa copia. Se repitió por separado con una copia de la base local de 272 partidos y pasó. Presupone la semana 11 activa, por lo que no acredita la jornada vigente.
- Las pruebas cubren puntuación, desempates, bloqueos, clasificación en vivo, playoffs, preferencias, notificaciones y sincronización. La consulta de prueba a ESPN obtuvo 16 eventos de la primera semana. El recorrido de navegador usó datos simulados, sin sincronización externa del servidor ni recordatorios. El partido de las 20:55 UTC apareció a las 2:55 p. m. de Ciudad de México.
- No se comprobó producción, hardware móvil, Safari, Firefox, lectores de pantalla, entrega real de correo o push ni un partido en vivo de principio a fin. La auditoría no modifica código, API ni esquema de la aplicación.
