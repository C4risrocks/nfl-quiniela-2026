# Picks de la comunidad y actualizaciones en vivo

## Qué fallaba

En Pronósticos y En Vivo, abrir la lista antes del cierre dejaba guardada la primera respuesta incluso si mostraba Fair Play o fallaba la red. Al simular el inicio, el servidor ya entregaba la lista y el navegador seguía mostrando el aviso. En Vivo también omitía el primer kickoff de la semana en la barra de consenso de las tarjetas y sustituía la sección completa durante las actualizaciones automáticas.

## Comportamiento esperado

- Con cierre individual, cada partido revela los pronósticos cuando deja de ser editable. Que la jornada esté activa no basta para revelar partidos futuros. Con cierre semanal se usa el primer inicio de la jornada. Se mantienen el bloqueo manual y la gracia de la semana 1.
- La lista muestra la hora de cierre en Ciudad de México, vuelve a consultar al abrirse, al llegar el cierre, al recibir actualizaciones y cada 25 segundos mientras está abierta y visible. El servidor decide siempre qué mostrar. Una consulta que falla o tarda más de diez segundos ofrece reintento.
- Las respuestas automáticas actualizan los elementos que cambiaron mediante Alpine Morph. Las consultas periódicas y los eventos de ESPN se mantienen. Elegir otro partido o cambiar de jornada sigue siendo una navegación explícita.
- El análisis y el asesor ocultan los porcentajes protegidos. El asesor usa su estimación neutral cuando no dispone de consenso. Los registros borrados sin equipo ni marcadores se excluyen del recuento.

## Cómo comprobarlo

Usar una base aislada con dos participantes y partidos pasados y futuros. La prueba de Go `TestCommunityVisibilityAcrossViews` contrasta comunidad, matriz y duelo con ambos cierres, bloqueo manual, reapertura, partido en vivo y final.

En Chromium se comprobó lo siguiente con partidos y eventos simulados.

1. Abrir un panel antes del cierre. Mantenerlo abierto al pasar la hora programada y verificar que revela a los jugadores sin navegar. Cerrar y abrir de nuevo para comprobar una consulta nueva.
2. Simular un error HTTP 500 y una espera superior al límite. Pulsar Reintentar y comprobar que se recupera la lista. Modificar un marcador de otro partido y verificar que conserva el valor.
3. En En Vivo elegir la vista compacta y la pestaña de picks. Guardar referencias al contenedor, partido, panel, selector y tarjeta destacada. Cambiar el marcador de 7–10 a 7–13 y 7–17, y repetir el último evento sin cambios. Comprobar que los nodos siguen conectados y que la posición vertical de la tarjeta no cambia.
4. Mantener el diálogo de rivales abierto y escribir en la búsqueda. Durante otra actualización comprobar el foco, el texto y el marcador. Verificar que el duelo abierto sigue visible y las tablas de matriz y posiciones mantienen su identidad.

La verificación no cubre una transmisión completa de producción ni navegadores físicos móviles.
