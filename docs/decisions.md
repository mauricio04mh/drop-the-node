# Decisiones de diseño

Este documento recorre los problemas que el sistema tiene que resolver. Para cada uno explica en qué consiste, qué soluciones existen y con qué costes, cuál se eligió y por qué, y qué garantías, límites y supuestos se declaran.

Las decisiones no son definitivas: si aparece una opción mejor, se revisan.

El sistema tiene dos implementaciones: el prototipo sobre Ray, en Python, y la versión nativa, en Go, donde cada mecanismo distribuido es código propio. Las decisiones valen para las dos. Donde el prototipo hace algo distinto, una línea **En el prototipo** lo indica.

Notación usada en todo el documento:

- **S:** número de almacenes.
- **N:** número de réplicas de cada objeto.
- **F:** número de almacenes caídos a la vez que el sistema debe soportar.

---

## Qué debe hacer el sistema

### El problema

Antes de decidir cómo distribuir nada hay que fijar qué operaciones se ofrecen, porque cada una impone sus propias exigencias: una operación que modifica datos ya guardados obliga a coordinar las réplicas, y una que solo añade datos nuevos no.

### Decisión

El sistema ofrece cuatro operaciones:

- **Subir** una pista con licencia adecuada.
- **Buscar y listar** pistas por sus metadatos.
- **Reproducir** una pista desde almacenamiento distribuido, y seguir dando servicio útil si cae una fuente y queda otra válida.
- **Retirar** una pista, por ejemplo si se descubre que no tenía una licencia adecuada o que sus metadatos están mal. La retirada es definitiva.

No se ofrece **editar** una pista ya subida: para corregir algo, se sube de nuevo y se retira la anterior (ver «Cómo se retira una pista»). La razón está en «Dónde viven los metadatos de cada pista»: sin edición, ningún dato guardado cambia nunca, y eso evita tener que ordenar escrituras entre réplicas.

Metadatos mínimos de una pista:

| Campo | Contenido |
|---|---|
| `title` | Título. |
| `artist` | Autor o intérprete. |
| `duration` | Duración en segundos, calculada al subir a partir de los segmentos de audio. |
| `license` | Licencia, obligatoria y de una lista cerrada: `CC0-1.0`, `CC-BY-4.0`, `CC-BY-SA-4.0`, `CC-BY-NC-4.0`, `public-domain`. Una subida sin licencia válida se rechaza con `Invalid`. |

La lista se puede ampliar sin afectar a ninguna otra decisión.

### Modelo de fallos

«Tolerante a fallos» solo significa algo si se dice a qué fallos. Cada almacén corre en su propio nodo (ver «Qué es un nodo»), y se toleran:

- **Caídas de proceso con recuperación** (*crash-recovery*): un almacén puede detenerse de golpe y volver más tarde con lo que tenía guardado en disco.
- **Caídas de nodo:** un nodo entero se detiene de golpe, con todos sus procesos. Puede volver con su disco, volver sin él o no volver.
- **Lentitud:** un almacén vivo puede tardar más de lo esperado en responder, porque está sobrecargado o porque la red hasta él va lenta.
- **Pérdida de mensajes** en la red.
- **Particiones de red:** grupos de nodos que dejan de alcanzarse entre sí y vuelven a alcanzarse más tarde (ver «Qué pasa durante una partición»).
- **Corrupción de datos en disco**, que se detecta y se repara.

Para el cliente, un almacén que no responde es indistinguible de uno caído, así que cuenta como caído: todas las garantías valen contando juntos los caídos y los inaccesibles. Dos clientes que alcanzan almacenes distintos nunca ven datos contradictorios, porque los objetos no cambian: como mucho, uno ve algo que el otro todavía no ve.

El objetivo de tolerancia es **dos componentes caídos a la vez**, sean dos procesos, dos nodos o un proceso y otro nodo: el cliente sigue funcionando y el sistema vuelve solo a su redundancia. Ningún componente existe una sola vez si su caída afecta al cliente o a la recuperación.

Cada fallo se puede provocar a voluntad (principio P8):

| Fallo | Cómo se provoca |
|---|---|
| Caída de un proceso | `kill -9` al proceso del almacén dentro de su nodo |
| Caída de un nodo | Detener de golpe su contenedor |
| Nodo que vuelve sin disco | Arrancar el contenedor con el volumen de datos vacío |
| Almacén colgado | Congelar su proceso (`SIGSTOP`) y reanudarlo (`SIGCONT`) |
| Red lenta o con pérdidas | `tc netem` en la interfaz del nodo: retraso, variación y pérdida |
| Partición | Cortar el tráfico entre grupos de nodos y restablecerlo |
| Respuesta perdida | Descartar todo lo que envía un nodo, que sigue recibiendo peticiones y haciéndolas |
| Copia dañada | Cambiar un byte de un objeto en el disco del nodo |

En la versión nativa, cada uno es una orden de `cluster.sh`, que lo anota con su hora en `logs/faults.jsonl`. Los fallos de red los aplica un contenedor auxiliar que entra en la red del nodo, así que los nodos no necesitan privilegios. En una partición, cada nodo descarta lo que llega de los otros grupos: nadie recibe un error, los mensajes simplemente no llegan.

No se toleran comportamientos maliciosos (fallos bizantinos): los nodos autenticados se consideran honestos (ver «Quién puede hacer qué»). Los nodos son contenedores en una misma máquina física: comparten núcleo, disco y alimentación, así que un fallo de la máquina los afecta a todos a la vez (fallo correlacionado), y los nodos son dominios de fallo independientes solo para lo que se provoca dentro de ellos.

**En el prototipo** todos los almacenes son procesos de una sola máquina, sin nodos ni red entre ellos: se provocan la caída de un proceso, el almacén colgado y la copia dañada, pero no la caída de un nodo ni los fallos de red. Tampoco se tolera la caída de los procesos de Ray, que el prototipo supone que no fallan. `gcs_server` es uno solo y guarda en memoria el registro de los actores y la decisión de reiniciarlos. Se comprobó matándolo mientras sonaba una pista: los clientes ya conectados siguieron funcionando, porque hablan directamente con los almacenes, pero ningún cliente nuevo pudo conectarse, y a los 60 s se cerraron todos los procesos de Ray, almacenes y reproducción incluidos. Es un punto único de fallo del middleware, no del diseño: la versión nativa no tiene ningún componente central.

---

## Cuántas copias guardar de cada objeto y en cuántos almacenes

### El problema

Un almacén puede caer en cualquier momento, y lo que guarda deja de estar accesible. Replicar responde a dos preguntas distintas: si el sistema puede seguir **leyendo y escribiendo** con almacenes caídos (disponibilidad) y si un dato confirmado **sigue existiendo** después de esas caídas (durabilidad).

Hay que fijar S y N para un F dado. Además, las réplicas solo protegen si no fallan a la vez: dos copias en el mismo dominio de fallo cuentan como una ante un fallo correlacionado.

### Posibles soluciones

**Una réplica en cada almacén (S = N).** Es lo más simple y no hay que decidir dónde va cada copia. Pero si toda escritura debe llegar a todas las réplicas (lectura de una, escritura en todas), un solo almacén caído bloquea las escrituras. Y tras una caída no queda ningún almacén donde reponer la copia perdida.

**Quórums sobre un conjunto fijo de réplicas.** Una escritura espera a W réplicas y una lectura consulta R, con R + W > N para que toda lectura vea la última escritura. Es la solución estándar para datos que cambian. Con N = 3 y W = R = 2 tolera una caída pero no dos; tolerar dos exige N = 5 réplicas de cada objeto.

**Menos réplicas que almacenes, colocando cada réplica en almacenes vivos (S > N).** Cada objeto se escribe en N de los S almacenes, y si uno está caído se usa otro. Funciona sin quórums **solo si los objetos no cambian**: sin versiones, cualquier copia es correcta (se comprueba con su hash) y no hay lecturas desactualizadas que evitar, así que basta leer de una réplica. Para seguir funcionando con F caídas:

- leer exige N ≥ F + 1, para que quede viva al menos una réplica;
- escribir exige S − F ≥ N, para que queden almacenes vivos suficientes donde colocar las N réplicas.

Combinaciones de esta familia (caídas toleradas al leer / al escribir):

- **3 almacenes, 2 réplicas (1 / 1):** mientras se repone una réplica perdida, el objeto vive en un solo almacén, y una segunda caída en ese intervalo lo pierde.
- **4 almacenes, 3 réplicas (2 / 1):** con dos caídos ya no se puede escribir con 3 réplicas.
- **5 almacenes, 3 réplicas (2 / 2):** tolera dos caídas en todas las operaciones.
- **7 o más almacenes, 3 réplicas (2 / 4 o más):** más margen para escribir y reponer, pero la tolerancia al leer depende de N y no mejora.
- **5 almacenes, 4 o más réplicas (3 / 1):** más tolerancia al leer, a costa de espacio y de la capacidad de escribir con dos caídos.

### Decisión

**5 almacenes y 3 réplicas por objeto. Se lee de cualquier réplica válida y se escribe en 3 almacenes vivos.** Ambos números son configuración (`DTN_NUM_STORES`, `DTN_REPLICAS`).

Es la combinación más pequeña que tolera dos caídas tanto al leer como al escribir. Con dos réplicas, una segunda caída durante la reposición pierde datos, y por eso 3 réplicas es el valor habitual en almacenamiento distribuido. Los quórums no hacen falta, porque su objetivo (que las lecturas vean la última versión) no existe con objetos inmutables. Usarlos exigiría 5 réplicas de cada objeto para la misma tolerancia, un 67 % más de espacio sin ninguna garantía adicional.

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho 2 almacenes caídos, todo objeto confirmado sigue legible y toda escritura puede guardar sus 3 réplicas. |
| Límite | Con 3 o más caídos, algunas pistas no se pueden reproducir. El sistema responde `Unavailable` y nunca entrega datos incorrectos. |
| Supuesto | Cada almacén está en su propio nodo, y los nodos no fallan a la vez salvo por un fallo de la máquina física que los aloja. |
| Supuesto | En el prototipo, los procesos de Ray (`gcs_server` y `raylet`) no fallan. Si cae `gcs_server`, a los 60 s se cierran todos los procesos del sistema. |

---

## Cómo sabe cada cliente qué almacenes existen

### El problema

Para leer o escribir, un cliente necesita saber qué almacenes forman el sistema y cómo llegar a cada uno. Conviene separar tres cosas: el **nombre lógico** de un almacén (`store-3`), el **proceso** que lo ejecuta en cada momento y la **dirección** donde escucha. Un almacén que se reinicia es el mismo almacén lógico en un proceso nuevo.

### Posibles soluciones

**Configuración estática.** La lista de nombres es configuración que todos los clientes comparten. No hay ningún componente extra que pueda fallar, pero cambiar el conjunto de almacenes exige cambiar la configuración, y una lista desactualizada puede durar indefinidamente.

**Registro de servicios.** Los almacenes se registran en un servicio central, con renovación periódica (*leases*) para eliminar a los que dejan de renovarse. Se adapta a cambios, pero el registro es en sí mismo un sistema distribuido: si es único es un punto único de fallo, y si se replica necesita coordinación entre sus réplicas.

**Pertenencia por gossip.** Cada almacén difunde lo que sabe de los demás y la información converge de forma probabilística. No tiene punto central, pero añade sospechas falsas, información desactualizada en circulación y números de encarnación para distinguir rumores viejos de estado actual.

### Decisión

**Configuración estática de los nombres lógicos, con un saludo que comprueba la identidad.** Con un conjunto pequeño y controlado de almacenes, una lista fija es más simple y más correcta que un registro o un protocolo de gossip, y no introduce ningún componente nuevo que pueda fallar. Un registro único sería un punto único de fallo, y replicarlo exigiría coordinar sus réplicas para un conjunto que no cambia. Los clientes trabajan siempre con el nombre lógico, nunca con el proceso o la dirección, de modo que un almacén reiniciado sigue siendo el mismo para todos.

1. **Archivo de miembros.** Un archivo, el mismo para todos los procesos, da para cada nombre lógico su dirección (`store-3 → 10.77.0.13:7400`). Las direcciones son IP fijas de la red de los nodos, sin resolución de nombres de por medio.
2. **Encarnación.** Cada almacén guarda en su carpeta de datos un contador que incrementa y fuerza a disco en cada arranque. Distingue un proceso nuevo del mismo almacén lógico de uno anterior: lo que llega con una encarnación vieja es de un proceso que ya no existe. Si el disco se vacía, el contador vuelve a 1 y puede repetirse; por eso cada arranque saca además un identificador al azar, que no depende del disco. El contador es para quien lee los registros, y el identificador, para saber si un almacén se ha reiniciado.
3. **Saludo.** Al conectarse a un almacén, el cliente o el otro almacén pide `ping` y comprueba que responde el nombre lógico esperado en esa dirección, con el mismo S, el mismo N y la misma versión de protocolo. Si no coincide, no trabaja con él y lo registra. Un cambio de encarnación se registra y no invalida nada: los objetos del almacén no cambian al reiniciarse. Además, cada petición lleva el nombre, S, N y la versión que espera quien la envía, y el almacén rechaza sin ningún efecto la que no coincide: gRPC reconecta por su cuenta, y tras una reconexión en esa dirección puede responder otro proceso.
4. La autenticación del saludo la da el certificado de cada nodo (ver «Quién puede hacer qué»): una dirección que responde con otro nombre, o sin certificado válido, no es un miembro.

**En el prototipo** no hay archivo de miembros ni direcciones: los almacenes son actores con nombre en el espacio de nombres de Ray, que los localiza por su nombre, y la encarnación solo se ve en `ping`.

Cada proceso lee su configuración de su propio entorno, así que nada impide por sí solo que un cliente arranque con otro S u otro N. Con otro S calcularía otros órdenes de colocación; con otro N escribiría otro número de copias y decidiría mal entre `NotFound` y `Unavailable`. Por eso que todos usen los mismos valores se comprueba en vez de suponerse:

1. Cada almacén informa en `ping` del S y el N con que arrancó. Al arrancar los almacenes, y al conectarse un cliente u otro almacén (en el prototipo, el agente de reparación), se comparan con los propios y, si no coinciden, el proceso se niega a trabajar con un error que dice qué almacén discrepa.
2. La carpeta de datos guarda S y N la primera vez que arrancan los almacenes, y arrancarlos después con otros valores se rechaza. Los datos sobreviven a los procesos: cambiar S reordenaría la colocación de todo lo guardado, y cambiar N cambiaría cuántas copias se esperan de cada objeto.
3. El archivo de miembros debe listar exactamente S almacenes, y cada proceso lo comprueba al arrancar. S no se deduce de lo que contenga el archivo: un almacén borrado o añadido por error cambiaría el orden de colocación de todo lo guardado sin que nadie lo hubiera decidido.

Los demás parámetros pueden ser distintos en cada proceso: cada cliente tiene su propio detector de fallos, y quien pide un borrado indica de forma explícita sus segundos.

| Tipo | Declaración |
|---|---|
| Supuesto | El conjunto de almacenes no cambia mientras el sistema funciona. |
| Corrección | Ningún proceso lee ni escribe con un S o un N distintos de los de los almacenes que le responden al conectarse. |
| Corrección | Ningún proceso trabaja con un almacén cuyo nombre lógico no es el que el archivo de miembros asocia a esa dirección. |
| Corrección | Ningún proceso arranca con un archivo de miembros que no liste exactamente S almacenes. |
| Límite | Un almacén que no responde al conectarse no se comprueba. |
| Límite | Cambiar S o N exige empezar con una carpeta de datos vacía: no hay migración. Cambiar la dirección de un nodo exige cambiar el archivo de miembros. |

---

## Qué es un nodo

### El problema

Un nodo es un participante que se ejecuta y falla de forma independiente. Hay que decidir qué es un nodo en este despliegue, porque eso fija qué fallos se pueden provocar: la caída de un nodo entero se lleva todos sus procesos, y los fallos de red (lentitud, pérdida, particiones) solo se pueden provocar entre nodos si cada uno tiene su propia red. Además, cada almacén necesita su propio disco, que pueda perderse con él.

### Posibles soluciones

**Procesos de una misma máquina.** Arrancar y matar es inmediato y no hace falta nada más. Pero todos comparten la red de bucle local: no se puede hacer lento a un almacén concreto ni separar dos grupos, y «caída de un nodo» se reduce a matar unos procesos elegidos a mano.

**Espacios de nombres de red de Linux.** Cada nodo tiene su propia interfaz, así que se pueden provocar retrasos, pérdidas y particiones por nodo. Exige guiones propios con privilegios de administrador para crear las interfaces y arrancar procesos dentro, y el disco no queda aislado.

**Contenedores, uno por nodo, arrancados por un guion propio.** Cada contenedor tiene su red, su volumen de datos y sus procesos: detenerlo de golpe es la caída del nodo entero, y dentro de él se provocan retrasos y pérdidas en su interfaz. El guion decide la red, las direcciones y los volúmenes, sin herramientas que tomen decisiones de despliegue por su cuenta. Los nodos siguen compartiendo el núcleo y la máquina.

**Máquinas virtuales o físicas.** Fallos más independientes, pero el despliegue no se reproduce en un solo ordenador.

### Decisión

**Un contenedor por nodo, arrancado por un guion propio.**

1. Una red propia con una IP fija por nodo, la que figura en el archivo de miembros (ver «Cómo sabe cada cliente qué almacenes existen»).
2. Cada nodo tiene un volumen con su carpeta de datos. Vaciarlo simula un nodo que vuelve sin disco.
3. El primer proceso del contenedor es el supervisor del nodo, que arranca el almacén (ver «Qué pasa cuando un almacén cae y vuelve»). Si el supervisor muere, muere el contenedor: es una caída del nodo, que ya está cubierta.
4. Los clientes corren fuera de los nodos de almacenamiento.
5. El ejecutable del almacén no depende de los contenedores: se configura con el archivo de miembros y variables `DTN_`, así que las pruebas lo arrancan también como procesos locales.

| Tipo | Declaración |
|---|---|
| Supuesto | Los nodos comparten la máquina física. Son independientes para las caídas de proceso, de nodo y de red que se provocan, no para un fallo de la máquina. |

**En el prototipo** todos los almacenes son procesos de una sola máquina, lanzados por Ray.

---

## Cómo se comunican los procesos

### El problema

Clientes y almacenes, y los almacenes entre sí, se piden operaciones a través de la red. Hace falta un formato de mensajes y un transporte, y el comportamiento ante fallos de la red forma parte del diseño: una petición puede no llegar, llegar y perder su respuesta, o tardar. El mecanismo elegido no debe decidir por su cuenta a qué almacén se pide algo ni si se repite: elegir réplica, repetir y cambiar de fuente son decisiones del cliente (ver «De qué réplica se lee»).

### Posibles soluciones

**Protocolo propio sobre TCP, con tramas.** Control total de cada byte, de la multiplexación y de la cancelación. Hay que programar y probar la delimitación de mensajes, la correspondencia de respuestas, los plazos, la cancelación y la codificación de errores, sin ganar ninguna garantía.

**HTTP con JSON.** Herramientas comunes y fácil de inspeccionar. Los objetos binarios hay que codificarlos o mandarlos aparte, y los plazos, la cancelación, el envío por partes y los errores se resuelven a mano.

**gRPC con Protocol Buffers.** Contrato con tipos y generación de código, plazos que el servidor conoce, cancelación que llega al servidor, códigos de estado y flujos para enviar un objeto grande por partes. Tiene comportamientos propios que hay que controlar: puede reintentar por su cuenta, elegir entre varias direcciones y reconectar.

### Decisión

**gRPC con Protocol Buffers, usado de forma explícita.**

1. **Una conexión por almacén**, abierta a la dirección del archivo de miembros. Sin resolución de nombres ni reparto de carga de gRPC: a qué almacén va cada petición lo decide el cliente.
2. **Sin reintentos automáticos** de gRPC. Repetir una petición es una decisión de la aplicación, que sabe qué operaciones son idempotentes (ver «Qué hace el reproductor cuando una lectura falla»). Queda una excepción que gRPC no permite apagar: reenvía por su cuenta una petición que ningún almacén llegó a procesar. No puede causar un segundo efecto.
3. **Plazos y cancelación** en cada petición. Cuando el cliente cancela la lectura duplicada que sobra, el almacén lo ve y deja de enviar.
4. **Errores:** cada error del contrato (`NotFound`, `Unavailable`, `Corrupt`, `Invalid`, `Conflict`) viaja con un código de estado y un detalle que conserva su clase y sus campos, como el motivo de saturación o el `op_id`.
5. **Objetos grandes:** el original de una subida, de hasta `DTN_MAX_UPLOAD_BYTES`, viaja en un flujo de trozos de 1 MiB, que el almacén escribe en disco según llegan, sin tener el objeto entero en memoria; los segmentos, manifiestos y lápidas caben en el primer trozo. Las respuestas que crecen con el número de objetos (`search`, `inventory` y `survey`) también van en un flujo, porque gRPC limita cada mensaje a 4 MiB. Una respuesta cortada es un error, nunca una respuesta más corta.
6. Los comportamientos de gRPC de los que depende el diseño (que una llamada cancelada llega al servidor, que un plazo vencido no deja la llamada abierta, qué ve el cliente si el servidor muere a mitad, que no hay reintentos ocultos) se fijan con pruebas antes de depender de ellos.

| Tipo | Declaración |
|---|---|
| Corrección | Ninguna petición se repite ni se dirige a otro almacén sin que lo decida el código del sistema. |
| Límite | Un plazo vencido no dice si la petición tuvo efecto: las escrituras con error tienen resultado incierto (ver «Cuándo se considera completa una subida»). |

**En el prototipo** cada llamada es una llamada a un actor de Ray, que la serializa y la lleva por una conexión directa con el proceso del almacén.

---

## Dónde viven los metadatos de cada pista

### El problema

Además de los bytes de sus fragmentos, cada pista necesita dos tipos de información:

- **Metadatos:** lo que se busca y se lee (título, artista, licencia, duración).
- **Manifiesto:** la receta para reconstruir la pista, es decir, la lista ordenada de sus fragmentos, cada uno identificado por su SHA-256.

Sin el manifiesto, los fragmentos son bytes sueltos. La pregunta de fondo es dónde vive la autoridad sobre este estado y qué pasa con él cuando cae el proceso que lo guarda: un proceso guarda su estado en memoria, y si muere sin haberlo replicado, ese estado desaparece.

Si toda la información de las pistas viviera en un solo nodo y este cayera, los fragmentos quedarían huérfanos y no se podría buscar, listar, subir ni empezar a reproducir, aunque todos los datos siguieran en los almacenes. Una reproducción ya empezada sí terminaría, porque el cliente ya tiene el manifiesto.

### Por qué importa que los datos no cambien

Replicar estado que **cambia** obliga a que todas las réplicas apliquen los cambios en el mismo orden. Si dos clientes editan el título casi a la vez y cada réplica recibe las ediciones en distinto orden, las réplicas terminan con versiones distintas. Evitarlo requiere un orden autoritativo de escrituras: un líder que lo fije y, si el líder puede caer, consenso para elegir otro sin que dos nodos se crean líderes a la vez.

Replicar estado que **nunca cambia** no tiene ese problema: una réplica tiene el dato o no lo tiene, pero nunca una versión distinta. Los fragmentos son inmutables por construcción, porque su identificador es el hash de su contenido. Los manifiestos y los metadatos también lo son si no se permite editar.

### Posibles soluciones

**Un catálogo central.** Un nodo guarda metadatos y manifiestos. Es lo más simple, y la búsqueda se hace en una sola consulta. Pero es un punto único de fallo: su caída deja el servicio inutilizable.

**Un catálogo replicado, escribiendo en todas sus réplicas.** Dos o más nodos catálogo idénticos: se escribe en todos y se lee de cualquiera. Tolera la caída de un catálogo y funciona sin conflictos porque lo que guarda no cambia. A cambio, añade otro tipo de nodo, un segundo mecanismo de replicación distinto del de los fragmentos y una decisión más: qué hacer con una subida mientras un catálogo está caído.

**Un catálogo con primario y respaldo.** Un primario recibe todas las escrituras y fija su orden, y las reenvía a un respaldo. Es lo necesario si los metadatos se pueden editar. Pero cuando el primario cae hay que decidir que el respaldo lo sustituya sin que ambos se crean primarios a la vez (*split brain*). Hacerlo bien es un problema de consenso.

**Metadatos y manifiestos guardados en los propios almacenes.** El manifiesto, con los metadatos dentro, es un objeto inmutable más, identificado por su hash y replicado igual que los fragmentos. Para buscar, el cliente consulta a todos los almacenes a la vez y reúne las respuestas (*scatter/gather*). No añade ningún nodo ni ningún mecanismo nuevo de replicación. A cambio, buscar y listar implica consultar a todos los almacenes, y hay que fijar un plazo y saber qué hacer si alguno no responde.

### Decisión

**Metadatos y manifiestos se guardan en los almacenes, replicados como un objeto más.**

Cumple el requisito de seguir dando servicio si cae una fuente en todas las operaciones (subir, buscar, listar, reproducir y retirar), con el mismo mecanismo de replicación que ya hacía falta para los fragmentos. Responde a la pregunta de quién posee el estado sin introducir ninguna autoridad central, y evita el consenso porque el modelo de datos elimina la necesidad de ordenar escrituras: la forma más barata de coordinar réplicas es no necesitar coordinarlas.

Funcionamiento:

1. El identificador de una pista es el SHA-256 de su manifiesto.
2. **Buscar y listar:** el cliente consulta a todos los almacenes a la vez, con plazo. Cada almacén filtra sus manifiestos, y el cliente une las respuestas, elimina los repetidos y descarta las pistas retiradas.
3. **Reproducir:** el cliente obtiene el manifiesto de cualquier almacén que lo tenga.

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho 2 almacenes caídos, la búsqueda devuelve todas las pistas confirmadas y no retiradas. |
| Supuesto | Los metadatos no se editan. |

Si en el futuro hiciera falta editar metadatos, esta decisión dejaría de ser correcta: las réplicas podrían divergir, y la opción adecuada pasaría a ser un catálogo con orden único de escrituras (primario y respaldo con consenso).

---

## Cómo se escriben los manifiestos y las lápidas

### El problema

El identificador de una pista es el hash de su manifiesto, y el de una lápida, el hash de su contenido. Si dos clientes escriben el mismo manifiesto con bytes distintos (otro orden de los campos, otros espacios, otra forma de escribir un número), obtienen identificadores distintos para la misma pista, y la repetición segura de una subida deja de funcionar. Además, cada almacén tiene que distinguir manifiestos y lápidas de los segmentos para poder buscar entre ellos.

### Posibles soluciones

**JSON sin más reglas.** Fácil de leer y de escribir, pero el mismo contenido admite muchas escrituras distintas.

**Un formato binario propio.** Una sola forma de escribir cada contenido, pero hay que programar y documentar el formato, y deja de poder leerse a simple vista.

**JSON canónico:** claves ordenadas, sin espacios, en UTF-8, con números enteros o decimales escritos siempre igual. Se lee a simple vista y el mismo contenido produce siempre los mismos bytes.

### Decisión

**JSON canónico, con un campo `type` que distingue manifiestos y lápidas.**

- Claves en orden alfabético, sin espacios, codificado en UTF-8. Las duraciones se guardan en milisegundos enteros, para no depender de cómo se escriben los decimales.
- **Manifiesto:** `{"artist", "duration_ms", "init", "license", "original", "segments": [{"duration_ms", "id"}, …], "title", "type": "manifest", "version": 1}`.
- **Lápida de una grabación:** `{"original", "reason", "track_id", "type": "tombstone", "version": 1}`, donde `original` es el hash del archivo original de la pista.
- **Lápida de solo una pista:** `{"reason", "scope": "track", "track_id", "type": "tombstone", "version": 1}`. No lleva `original`, así que no alcanza a otras pistas. **En el prototipo** no existe.
- Al guardar un objeto, el almacén intenta leerlo como JSON con un `type` conocido. Si lo consigue, lo añade a su índice de manifiestos o de lápidas; si no, es un segmento o un original, y lo trata como bytes opacos. Las lápidas se indexan por `track_id` y, las de una grabación, también por `original`.
- **Las dos implementaciones escriben los mismos bytes.** Así, la misma subida da el mismo identificador en las dos, y se pueden comparar con las mismas pistas. Las reglas exactas: los caracteres no ASCII se escriben tal cual en UTF-8, sin secuencias `\u`, y solo se escapan las comillas, la barra invertida y los caracteres de control; los números son siempre enteros. La versión nativa no usa la serialización JSON estándar de Go, que escapa `<`, `>` y `&`, sino un serializador propio, comprobado contra manifiestos y lápidas generados por el prototipo.

| Tipo | Declaración |
|---|---|
| Corrección | El mismo contenido de un manifiesto o de una lápida produce siempre el mismo identificador, lo escriba el cliente que lo escriba y con la implementación que sea. |

---

## Cómo se normalizan los textos de una pista

### El problema

El identificador de una pista depende de los bytes de su título y su artista. Un mismo texto puede llegar con bytes distintos: «Café» puede escribirse con la «é» como un solo carácter o como «e» seguida de un acento combinado, según el sistema o el teclado, y a veces con espacios de más al principio o al final. Sin tratarlo, la misma subida hecha desde dos máquinas produce dos pistas distintas y la repetición segura deja de funcionar entre clientes.

### Posibles soluciones

**Guardar el texto tal como llega.** Respeta exactamente lo escrito, pero el mismo título puede dar dos identificadores.

**Normalizar a NFC y quitar los espacios de los extremos.** NFC es la forma estándar de Unicode que escribe cada letra acentuada como un solo carácter. El texto que se ve es el mismo, y los bytes, también.

**Normalizar además mayúsculas y tildes.** También unificaría «Cafe» y «CAFÉ», pero cambia lo que el usuario escribió y lo que se muestra.

### Decisión

**NFC y sin espacios en los extremos.** Se aplica al validar los metadatos y al motivo de una retirada, antes de construir el manifiesto o la lápida. Los límites de longitud se miden después de normalizar. `decode_object` solo reconoce manifiestos y lápidas con los textos ya normalizados, para que un mismo contenido no tenga dos formas válidas. Las mayúsculas y las tildes solo se ignoran al buscar (ver «Cómo se busca una pista»), no al guardar.

| Tipo | Declaración |
|---|---|
| Corrección | El mismo título, artista o motivo escrito con distinta composición Unicode o con espacios en los extremos produce el mismo identificador. |

---

## Cómo se busca una pista

### El problema

Buscar es filtrar los manifiestos de cada almacén y unir las respuestas (ver «Dónde viven los metadatos de cada pista»). Falta fijar qué significa que una pista «coincide» con una consulta y en qué orden se devuelven los resultados. Como cada almacén filtra los suyos y el cliente une las respuestas, la regla tiene que dar lo mismo se aplique donde se aplique, y el resultado tiene que ser el mismo sea cual sea el orden en que respondan los almacenes.

### Posibles soluciones

**Coincidencia exacta por campo** (`artist = "Ana"`). Simple y sin ambigüedad, pero obliga a escribir el nombre exacto, con sus mayúsculas y tildes.

**El texto de la consulta aparece dentro del título o del artista.** Más cómodo, pero «ana mar» no encuentra «Mar de Ana».

**Cada palabra de la consulta aparece dentro del título o del artista, sin distinguir mayúsculas ni tildes.** Encuentra la pista aunque las palabras estén en otro orden o en otro campo, y sigue siendo una función pura, igual en todos los almacenes.

**Índice de texto completo con relevancia.** Ordena por parecido, pero cada almacén puntuaría con sus propias estadísticas, así que unir respuestas de varios almacenes daría órdenes distintos según cuáles respondan. Es mucha maquinaria para un catálogo pequeño.

### Decisión

**Cada palabra de la consulta debe aparecer dentro de `title` o de `artist`, sin distinguir mayúsculas ni tildes. La consulta vacía coincide con todo. Los resultados se ordenan por `artist`, luego `title`, luego identificador.**

- La regla es la función pura `matches(metadata, query)` que ya prevé «Qué interfaz se ofrece».
- El orden lo aplica el cliente después de unir y quitar repetidos. Con un orden total, el mismo conjunto de pistas se devuelve siempre igual, respondan los almacenes en el orden que respondan.
- Una consulta de más de 200 caracteres se rechaza con `Invalid`.

| Tipo | Declaración |
|---|---|
| Corrección | El resultado no depende del orden en que respondan los almacenes. |

---

## Cuándo se considera completa una subida

### El problema

Una subida escribe muchos objetos (segmentos de audio, segmento inicial, original y manifiesto) en varios almacenes. Durante ese proceso pueden caer el cliente o los almacenes. Hay que decidir en qué momento la pista pasa a existir para los demás y qué significa la respuesta que recibe quien sube.

Además, cuando una escritura remota no responde, el cliente no sabe qué ocurrió: puede que la petición no llegara, que fallara antes de aplicarse, o que se aplicara y se perdiera la respuesta. Un plazo acota la espera, pero no demuestra que el efecto no ocurriera. El momento en que algo es durable y el momento en que el cliente recibe la confirmación no tienen por qué coincidir.

### Posibles soluciones

**Escribir el manifiesto primero.** La pista se vuelve visible antes de que existan sus fragmentos: una subida interrumpida deja una pista rota a la vista.

**Escribir el manifiesto al final, como punto de confirmación.** Los fragmentos se escriben antes, así que una pista solo puede verse cuando ya están todos guardados. Una subida interrumpida deja fragmentos sueltos que nadie ve.

**Commit atómico del manifiesto entre réplicas (dos fases).** El manifiesto aparece en todas sus réplicas o en ninguna. Pero exige un coordinador y un estado «preparado» durable en cada almacén, y si el coordinador cae en el momento equivocado los almacenes quedan bloqueados esperando su decisión.

**Repetición idempotente.** La subida se identifica por su contenido: subir lo mismo produce siempre los mismos identificadores. Un error significa «resultado incierto», y repetir la subida es seguro, porque no crea duplicados y completa las réplicas que falten.

### Decisión

**El manifiesto se escribe al final, como punto de confirmación, y la incertidumbre se resuelve con repetición idempotente, sin commit atómico.**

1. Primero se escriben, con todas sus réplicas, los segmentos de audio, el segmento inicial y el original.
2. Solo entonces se escribe el manifiesto, con todas sus réplicas.
3. Se distinguen dos momentos. La pista es **visible** desde que un almacén guarda su manifiesto, y **confirmada** cuando el manifiesto tiene todas sus réplicas. La subida responde con el identificador solo al confirmar.
4. Si la escritura del manifiesto falla a mitad, algún almacén puede tenerlo ya y la pista aparecer en las búsquedas aunque quien sube haya recibido un error. Por eso un error en la subida significa **resultado incierto**, no «no ocurrió». Impedir que una pista sea visible antes de confirmarse exigiría un commit atómico o un punto único que decida qué es visible: cualquier marca de confirmación escrita en varios almacenes puede quedarse a medias igual que el manifiesto.
5. El identificador de cada objeto, y por tanto de la pista, es el hash de su contenido. Funciona como clave de idempotencia: repetir una subida con resultado incierto no crea duplicados y completa las réplicas que falten. La reparación de réplicas también las completa.

El commit atómico en dos fases se descarta: puede bloquear y añadiría un coordinador, cuando la repetición idempotente llega al mismo resultado final sin coordinación. Ningún invariante de esta operación cruza fronteras de autoridad que obliguen a una transacción distribuida.

| Tipo | Declaración |
|---|---|
| Corrección | Toda pista visible tiene todos sus fragmentos guardados con todas sus réplicas. |
| Límite | Una pista puede ser visible sin estar confirmada: mientras se escribe su manifiesto, o tras una subida fallida, hasta que se repite o la reparación completa las réplicas del manifiesto. |
| Semántica | Un error al subir significa resultado incierto: la pista puede haber quedado visible. Repetir la subida es seguro y la completa. |

---

## Cómo se retira una pista

### El problema

La exigencia de licencia adecuada implica poder retirar una pista publicada sin derechos. Retirar es un cambio sobre datos ya guardados en varias réplicas, justo lo que el resto del diseño evita.

### Posibles soluciones

**Borrar el manifiesto de todas sus réplicas.** Si una réplica está caída durante el borrado y vuelve después, o la reparación de réplicas la vuelve a copiar, la pista reaparece.

**Un estado «retirada» modificable en un catálogo con orden de escrituras.** Funciona, pero devuelve el problema de ordenar escrituras entre réplicas.

**Lápidas.** Retirar consiste en guardar un objeto inmutable más, «la pista X está retirada», replicado como cualquier otro. La retirada es **monótona**: una vez retirada, una pista no vuelve a estar disponible. Por eso no necesita orden: dos réplicas pueden ir con retraso (una tiene la lápida y otra todavía no), pero nunca contradecirse.

### Decisión

**Retirada con lápidas.**

1. La lápida es un objeto inmutable, identificado por su hash. Lleva el identificador de la pista y, si retira la grabación, el hash de su archivo original.
2. **Dos alcances: la grabación o solo la pista.** El problema de una licencia es del audio, no del título: la lápida de la grabación, que es la normal, retira también cualquier otra pista con el mismo archivo original, ya subida o que se suba después. Unos metadatos mal escritos son un problema de la pista, no del audio: la lápida de solo la pista se pide de forma explícita y deja disponibles las demás. Con un solo alcance, el de la grabación, quitar una pista mal escrita prohibiría también su versión corregida; con solo el de la pista, una licencia se esquivaría cambiando el título.
3. **Se replica en todos los almacenes, no solo en N.** El cliente la escribe en todos los que responden y confirma cuando la tienen N; la reparación la copia después a los que faltan. Una lápida ocupa unos cientos de bytes, y así, pasada la reparación, cualquier almacén vivo conoce la retirada, aunque haya más de 2 caídos.
4. La búsqueda devuelve también las lápidas, y el cliente descarta las pistas retiradas y las que tienen el original de una grabación retirada.
5. Antes de empezar a reproducir, el cliente comprueba que no haya lápida (ver «Cómo encuentra el cliente la lápida de una pista»). Una reproducción ya empezada termina normalmente.
6. Antes de escribir una lápida, el cliente comprueba si lo que se pide ya está cubierto. Si lo está, no escribe otra, aunque el motivo sea distinto. La retirada de la grabación solo la cubre otra de la grabación; la de solo la pista, cualquiera de las dos. Así, quien retira una pista por sus datos y después descubre que no había licencia todavía puede retirar la grabación.

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho 2 almacenes caídos, una pista cuya retirada se confirmó no aparece en ninguna búsqueda completa posterior. Si se retiró la grabación, tampoco ninguna otra con el mismo archivo original. |
| Corrección | Retirar solo una pista no retira ninguna otra. |
| Objetivo | Tras la reparación, cada lápida está en todos los almacenes, y basta con que responda uno para ver la retirada. |
| Límite | El original se reconoce por su hash: recodificar o modificar el archivo esquiva la retirada. |
| Límite | La retirada de solo la pista no protege una licencia: el audio se puede volver a publicar. |
| Supuesto | Una retirada no se deshace. Deshacerla sería un cambio no monótono y volvería a exigir orden entre réplicas. |

---

## Qué pasa al volver a subir una pista retirada

### El problema

El identificador de una pista es el hash de su manifiesto. Si alguien vuelve a subir exactamente el mismo audio con los mismos metadatos que una pista retirada, obtiene el mismo identificador, y ese identificador ya tiene lápida. Si cambia los metadatos, obtiene otro identificador, pero el archivo original es el mismo, y lo que pase depende del alcance de la retirada (ver «Cómo se retira una pista»). Hay que decidir qué responde la subida y cuándo lo comprueba.

### Posibles soluciones

**Aceptar la subida en silencio.** Se escriben objetos que ya existen y se responde con el identificador. La pista sigue retirada, porque la lápida no se borra, pero quien sube cree que su pista es visible.

**Reactivar la pista.** La subida anula la lápida. Rompe la regla de que una retirada es definitiva y monótona, y con ello vuelve a exigir orden entre réplicas (ver «Cómo se retira una pista»).

**Rechazar la subida con `Conflict`.** La subida comprueba si existe lápida para ese identificador o ese original. Quien sube sabe que su pista no será visible y por qué.

### Decisión

**Rechazar con `Conflict`.**

1. **Antes de escribir nada**, la subida busca lápidas del identificador o del archivo original, con `tombstones(track_id, original)` enviada a todos los almacenes con plazo. Es posible porque el manifiesto, y por tanto el identificador, se construye en cuanto termina la recodificación: solo contiene hashes y metadatos.
2. Si encuentra alguna, responde `Conflict` sin haber escrito nada. Comprobarlo al final dejaría hasta 200 MB por réplica como basura hasta que pasara la limpieza.
3. Si no responden N o más almacenes, no puede afirmar que no haya lápida y responde `Unavailable`, también sin escribir nada.
4. Una retirada que llegue mientras la subida escribe no se pierde: su lápida retira la pista igualmente cuando se confirma.

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho 2 almacenes caídos, una subida nunca confirma una pista retirada, ni una cuya grabación se retiró, si la retirada se confirmó antes de empezar la subida. |

---

## Quién puede retirar una pista

### El problema

Retirar es definitivo. Si cualquiera puede hacerlo, cualquiera puede borrar del catálogo la pista de otro.

### Posibles soluciones

**Cualquiera.** No hay nada que construir, pero no protege contra el abuso.

**Solo quien la subió.** Exige identificar a quien sube y guardar esa identidad con la pista, por ejemplo con una clave pública dentro del manifiesto y una firma en la lápida.

**Solo quien tiene el papel de revisar licencias.** Exige identificar a cada cliente y que cada almacén compruebe su papel antes de guardar una lápida.

### Decisión

**Solo quien tiene el papel `curator`** (ver «Quién puede hacer qué»). Retirar responde a un problema de licencia, que no tiene por qué descubrir quien subió la pista, y vincular la retirada a quien sube obligaría a guardar su identidad en cada manifiesto. Un almacén solo guarda una lápida que llega de un cliente `curator` o, al reparar, de otro almacén.

| Tipo | Declaración |
|---|---|
| Corrección | Un cliente sin el papel `curator` no puede retirar ninguna pista: ningún almacén guarda una lápida que venga de él. |

**En el prototipo** no hay autenticación: cualquiera que use el sistema puede retirar cualquier pista.

---

## Cómo encuentra el cliente la lápida de una pista

### El problema

Antes de reproducir, antes de empezar a escribir una subida y antes de retirar, el cliente tiene que saber si una pista, o su archivo original, está retirada. Pero el identificador de la lápida es el hash de su contenido, que incluye el motivo, así que el cliente no lo conoce: solo conoce el identificador de la pista.

### Posibles soluciones

**Buscar en todo el catálogo y filtrar.** Reutiliza `search`, pero trae todos los manifiestos de todos los almacenes para responder una pregunta sobre una sola pista.

**Calcular el identificador de la lápida.** Solo es posible si la lápida no lleva motivo ni ningún otro dato variable, y entonces se pierde el motivo de la retirada.

**Una consulta por identificador de pista.** Cada almacén indexa sus lápidas por el `track_id` y, si lo llevan, el `original` (ver «Cómo se escriben los manifiestos y las lápidas») y responde si tiene alguna para esa pista o ese original. El cliente pregunta a todos los almacenes a la vez, con plazo.

### Decisión

**Una consulta por identificador de pista y por archivo original, `tombstones(track_id, original)`, enviada a todos los almacenes.**

- La consulta espera lo mismo que una búsqueda, `DTN_SEARCH_TIMEOUT_MS`, nunca el plazo entero de la operación. Un almacén caído responde con error enseguida, pero uno colgado (por ejemplo, separado por la red) no responde nunca: si la consulta esperase hasta el plazo de la operación, un solo almacén colgado retendría una subida hasta 600 s y el inicio de una reproducción hasta 30 s. Se comprobó congelando un almacén con `SIGSTOP`: antes de este límite la reproducción empezaba a los 30 s; con él, la subida y la retirada terminan en unos 4 s.
- Basta con que un almacén responda con una lápida válida (su hash coincide y su `track_id` o su `original` es el pedido) para que la pista esté retirada.
- Si ninguno la tiene, la pista solo se considera no retirada si no respondieron menos de N almacenes, con la misma regla que en «Cuándo se responde «no existe» y cuándo «no disponible»».
- Si respondieron menos, la comprobación no es concluyente. `upload` responde `Unavailable` sin escribir nada. `play`, en cambio, empieza a reproducir y lo indica en la sesión: es el mismo riesgo que ya acepta una búsqueda con `complete = false`, y el requisito de seguir sirviendo mientras quede una fuente válida pesa más. Como las lápidas acaban en todos los almacenes (ver «Cómo se retira una pista»), solo suena una pista retirada si la retirada es tan reciente que la reparación aún no la ha copiado y, además, faltan N almacenes o más.

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho 2 almacenes caídos, el cliente nunca toma por vigente una pista cuya retirada se confirmó. |
| Límite | Con 3 o más almacenes caídos, `play` puede reproducir una pista retirada, y lo indica. |
| Límite | Un almacén que tarda más de `DTN_SEARCH_TIMEOUT_MS` en responder cuenta como no respondido. Con 3 o más así, por carga y no por caída, `upload` responde `Unavailable` y `play` lo indica, igual que si estuvieran caídos. |

---

## Cómo se divide el audio en fragmentos

### El problema

Una pista se guarda y se transmite por fragmentos. La forma de dividirla decide si cada fragmento se puede decodificar por sí solo (y por tanto si se puede empezar en cualquier punto), cuánto audio contiene cada fragmento, si el búfer del reproductor se puede medir en segundos exactos y cuántos bytes de más añade el contenedor, que se multiplican por el número de réplicas.

Con fragmentos cortos, la reproducción empieza antes y un cambio de fuente repite poco. Con fragmentos largos hay menos peticiones y un manifiesto más corto.

### Posibles soluciones

**Por bytes, con tamaño fijo.** Independiente del formato y simple. Pero los cortes no coinciden con las tramas del audio: ningún fragmento se decodifica por sí solo, no se puede empezar a mitad de la pista y la duración de cada fragmento solo se puede estimar.

**Por tiempo, conservando el formato original.** Sin pérdida de calidad, pero cada formato se corta de forma distinta, algunos no se pueden cortar sin recodificar, y el cliente tendría que admitirlos todos.

**Por tiempo, recodificando a un formato único.** Cada segmento se decodifica por sí solo y tiene una duración conocida, y el cliente solo necesita un formato. La recodificación tiene pérdida. Dentro de esta familia, el códec y el contenedor importan. Medición con 60 s de audio, tasa objetivo de 128 kbit/s y segmentos de 2 s:

| Códec y contenedor | Bytes de más del contenedor | Segmentos decodificables | Reproducción continua |
|---|---|---|---|
| AAC en MPEG-TS | ≈ 24 % | 31/31 | sin huecos |
| AAC en ADTS | ≈ 0 % | 30/31: el último no contiene audio | sin huecos |
| Opus en Ogg | ≈ 0 % | 31/31 | **con huecos**: cada segmento descarta muestras al empezar |
| Opus en MPEG-TS | ≈ 48 % | 31/31 | sin huecos |
| AAC en fMP4 (CMAF) | ≈ 0 % | 31/31, con su segmento inicial | sin huecos |
| Opus en fMP4 (CMAF) | ≈ 0 % | 31/31, con su segmento inicial | sin huecos |

**Varias calidades por pista** (tasa de bits adaptativa): el cliente baja de calidad si la red empeora. Solo aporta algo cuando el ancho de banda varía.

**Según el contenido** (hash rodante, para deduplicar trozos repetidos): el audio casi nunca comparte trozos, y los cortes tampoco coinciden con las tramas.

### Decisión

**Opus en segmentos fMP4 según CMAF, el formato de segmentos común a HLS y DASH, de `DTN_SEGMENT_SECONDS` (2 s por defecto) y a una tasa objetivo de `DTN_AUDIO_BITRATE` (128 kbit/s por defecto). Cada segmento es un fragmento.**

1. Al subir, `ffmpeg` recodifica la pista y produce un **segmento inicial** (unos 730 bytes, con la descripción del códec) y los **segmentos de audio**. Cualquier segmento de audio se decodifica anteponiéndole el inicial.
2. El manifiesto guarda el identificador del segmento inicial y, en orden, el identificador y la duración de cada segmento de audio. Las duraciones salen de la lista de reproducción del empaquetador HLS de `ffmpeg`.
3. Al subir, antes de escribir nada, se decodifican todos los segmentos, en bloques de segmentos seguidos y con el inicial delante, que es como los recibe el decodificador al reproducir. Si un bloque da error, o si el audio que sale no dura lo que dice la lista de reproducción (con 20 ms de margen, lo que dura un paquete de Opus), la subida se rechaza con `Invalid`. Los hashes no cubren esto: solo dicen que los bytes no cambiaron, no que sean audio. Se mira la duración porque `ffmpeg` puede saltarse lo que no entiende y terminar sin error. Hay un bloque por núcleo, porque arrancar `ffmpeg` cuesta más que decodificar un segmento: con 10 minutos de audio y 12 núcleos, la comprobación añade 0,4 s a los 4,3 s de recodificar, y con un `ffmpeg` por segmento añadía 2,1 s. Solo el bloque que falla se vuelve a decodificar segmento a segmento, para que el error diga cuál es. **En el prototipo** no se hace esta comprobación: solo se mira que `ffmpeg` termine sin error y produzca al menos un segmento.
4. **El archivo original se conserva** como un objeto más, sin usarlo para reproducir. Permite volver a recodificar en el futuro, por ejemplo para añadir varias calidades, sin pedir de nuevo el archivo.

Por qué este formato:

- fMP4 casi no añade bytes, frente al 24 % o 48 % de MPEG-TS, y ese ahorro se multiplica por las 3 réplicas.
- Opus da mejor calidad por bit, está libre de patentes y en fMP4 se reproduce sin huecos.
- Las varias calidades no se adoptan porque los clientes y los nodos están en la misma máquina o en una red local, donde el ancho de banda no varía. Conservar el original permite añadirlas si ese supuesto cambia.

| Tipo | Declaración |
|---|---|
| Corrección | Todo segmento de audio confirmado se puede decodificar junto con el segmento inicial de su pista. En el prototipo es un supuesto: depende de que `ffmpeg` no se equivoque. |
| Supuesto | Lo que se reproduce es la versión recodificada, no el archivo subido byte a byte. El original se conserva aparte. |

---

## Cómo se garantiza que repetir una subida produzca lo mismo

### El problema

Repetir una subida con resultado incierto es seguro porque produce los mismos identificadores (ver «Cuándo se considera completa una subida»). Pero los segmentos no son el archivo subido: son el resultado de recodificarlo. Si recodificar dos veces el mismo archivo diera bytes distintos, repetir la subida crearía segmentos nuevos, un manifiesto nuevo y otra pista con otro identificador.

### Posibles soluciones

**Confiar en que la recodificación es determinista y comprobarlo.** No cambia nada del diseño, pero depende del comportamiento de `ffmpeg` y de su codificador.

**Identificar la pista por el hash del original y los metadatos, no del manifiesto.** El identificador no dependería de la recodificación, pero dos intentos podrían dejar dos juegos de segmentos distintos para la misma pista, y habría que decidir cuál es el bueno.

**Recodificar una sola vez y reutilizar el resultado.** El cliente guarda localmente los segmentos del primer intento y los reutiliza al repetir. No protege si el cliente que repite es otro o perdió su copia local.

### Decisión

**Recodificación determinista, comprobada y con la versión de `ffmpeg` fijada.**

- Se comprobó codificando dos veces el mismo audio con `ffmpeg` 6.1.1 (Opus a 128 kbit/s, segmentos fMP4 de 2 s): el segmento inicial, los 7 segmentos y la lista de reproducción coinciden byte a byte.
- Otra versión de `ffmpeg` o del codificador Opus puede producir otros bytes. La versión forma parte de la configuración y se registra al arrancar (principio P6).
- En la versión nativa, la subida trabaja sobre una copia privada del archivo. Se lee varias veces, para recodificarlo y para enviarlo a cada réplica, y si alguien lo cambiara entre medias, los segmentos y el original serían de grabaciones distintas.
- Una prueba sube el mismo archivo con el cliente de cada implementación y comprueba que el identificador es el mismo.

| Tipo | Declaración |
|---|---|
| Supuesto | Todos los clientes, de cualquiera de las dos implementaciones, usan la misma versión de `ffmpeg` con los mismos argumentos. Con versiones distintas, la misma subida puede producir pistas distintas, aunque nunca una pista incorrecta. |

---

## En qué almacenes se coloca cada réplica

### El problema

Cada objeto debe quedar en N de los S almacenes. Hay que responder a tres preguntas: en qué almacenes se escribe (y qué pasa si uno está caído), cómo sabe el lector dónde buscar, y dónde se crea una réplica nueva cuando hay que reponer una perdida. La colocación y la forma de encontrar los datos están relacionadas, pero son mecanismos distintos.

### Posibles soluciones

**Módulo del hash.** El objeto va al almacén `hash mod S` y a los siguientes. El lector calcula la ubicación sin información extra. Pero si uno de esos almacenes está caído al escribir, hay que rechazar la escritura o escribir donde la regla no dice. Y si cambia S, casi todos los objetos cambian de ubicación.

**Ubicación apuntada en el manifiesto.** Quien sube elige almacenes vivos y los apunta. El lector sabe exactamente dónde leer. Pero el manifiesto es inmutable: reponer una réplica en otro almacén lo deja desactualizado, así que en la práctica impide reponer.

**Al azar, sin apuntarlo.** Escribir es trivial, pero el lector tiene que preguntar a todos los almacenes por cada objeto.

**Directorio de ubicaciones.** Un servicio guarda dónde está cada réplica y se actualiza al reponer. Es flexible, pero el directorio es estado que cambia y debe estar replicado: los metadatos de encaminamiento se convierten en estado distribuido, con el problema de orden que el resto del diseño evita.

**Hashing consistente.** Almacenes y objetos se colocan en un anillo de identificadores, y cada objeto va a su sucesor y a los siguientes. Al añadir o quitar un almacén solo se mueven los objetos de su tramo. Con pocos almacenes el reparto es desigual si no se usan nodos virtuales.

**Rendezvous hashing (*highest random weight*).** Cada objeto ordena **todos** los almacenes según una puntuación `hash(almacén, objeto)`, y las réplicas van a los primeros vivos del orden. Cualquiera calcula el mismo orden, así que no hay ubicaciones que guardar. Al añadir o quitar un almacén solo se mueven los objetos que lo tenían entre sus primeros. El reparto es uniforme sin nodos virtuales, y reponer es natural: la réplica nueva va al siguiente del orden, que es donde la buscará el lector. Si al escribir se saltó un almacén caído, la réplica queda más abajo en el orden, y el lector tiene que seguir bajando.

### Decisión

**Rendezvous hashing.**

1. La puntuación de cada almacén para un objeto es el SHA-256 de su nombre lógico concatenado con el identificador del objeto. Los almacenes se ordenan de mayor a menor puntuación. Como se usa el nombre lógico, el orden no cambia si un almacén se reinicia.
2. **Escritura:** se intenta en ese orden, con plazo, hasta tener N réplicas confirmadas. Un almacén caído o sospechoso se salta; uno saturado se reintenta (ver «Qué hace un almacén cuando está al máximo de peticiones»).
3. **Lectura:** se sigue el mismo orden (ver «De qué réplica se lee»). Si fallan los primeros, se sigue bajando, y así se encuentran también las réplicas escritas tras un salto.
4. **Reposición:** la réplica que falte se crea en el primer almacén vivo del orden que no la tenga.
5. Los manifiestos, segmentos iniciales y originales usan su propio identificador. Las lápidas no siguen este orden: van a todos los almacenes (ver «Cómo se retira una pista»).

Frente al hashing consistente, ofrece las mismas propiedades ante cambios en el conjunto de almacenes y un reparto uniforme con pocos almacenes sin necesidad de nodos virtuales. Su coste, un hash por almacén y objeto, es irrelevante con 5 almacenes. Si el número de almacenes llegara a cientos, convendría pasar a un anillo con nodos virtuales, cuyas búsquedas son logarítmicas.

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho S − N almacenes caídos (2), toda escritura guarda sus N réplicas. |
| Corrección | Todos los clientes calculan el mismo orden, y como incluye todos los almacenes, quien lo recorre entero encuentra cualquier réplica confirmada que siga viva. |
| Límite | Con más de S − N almacenes caídos, las subidas fallan con `Unavailable`. |

---

## Cómo se reproduce una pista

### El problema

El requisito central es mantener un servicio útil durante la reproducción aunque caiga una fuente. Para demostrarlo hay que reproducir de verdad y, a la vez, **medir** cada corte: cuándo se queda el reproductor sin audio y durante cuánto tiempo.

### Posibles soluciones

**Consumo simulado a ritmo fijo.** Medible y reproducible, pero no suena: no demuestra que el audio entregado se pueda reproducir.

**Sonido real con un reproductor externo.** Suena con poco código, pero el reproductor tiene su propio búfer interno y no se puede saber con precisión cuándo se queda sin datos.

**Sonido real con decodificación propia y reloj propio.** El cliente controla cuándo entrega las muestras al dispositivo de audio, así que suena y cada corte se mide con exactitud. Requiere gestionar el proceso decodificador y la salida de audio.

**Descargar la pista completa y luego reproducir.** No es streaming: no existe el concepto de corte.

### Decisión

**Sonido real con decodificación propia y reloj propio.**

1. El cliente lanza `ffmpeg` como proceso hijo y le escribe el segmento inicial y, después, los segmentos de audio en orden. `ffmpeg` devuelve el audio decodificado (PCM).
2. El cliente entrega el PCM a la salida de audio del sistema, a la frecuencia de muestreo de la pista.
3. Un **corte** es el momento en que la salida de audio pide muestras y no hay. Se registra cuándo empieza y cuánto dura. Termina cuando vuelve a haber `DTN_RESUME_SECONDS` de audio decodificado: reanudar con lo justo para un instante provocaría otro corte enseguida.
4. **Pausa:** mientras quien escucha tiene la sesión en pausa (`pause()`), la salida recibe silencio y la posición no avanza. Como los fragmentos se piden según la posición, la sesión deja de pedir cuando el búfer está lleno y, al reanudar, sigue sin esperar. El tiempo en pausa no es un corte.
5. **Modo sin altavoces:** mismo reloj y misma medición, pero las muestras se descartan. Sirve para experimentos automáticos.
6. **Verificación:** cada segmento entregado ha pasado la comprobación de su hash, y al terminar se comprueba que se entregaron todos los del manifiesto, en orden y sin repetir.

Comprobado antes de depender de ello: escribiendo a `ffmpeg` por una tubería el segmento inicial y luego los segmentos uno a uno, el audio decodificado es idéntico, muestra a muestra, al de decodificar el archivo completo, y sale a medida que llegan los segmentos (2 s de audio por cada segmento de 2 s), no al cerrar la tubería.

**Salida de audio.** La tarjeta de sonido pide las muestras cuando las necesita (modelo de arrastre), así que un corte medido es un corte que se oye. Se descartaron enviar el audio a un reproductor externo, cuyo búfer interno sigue sonando después de que el del cliente se vacíe y desplaza los cortes medidos respecto a los oídos, y una biblioteca de audio distinta en cada implementación. Las dos usan PortAudio: el prototipo a través de `sounddevice` y la versión nativa con un enlace de Go a la misma biblioteca, de modo que una diferencia en los cortes entre las dos solo puede venir de la parte distribuida. La tarjeta de sonido pide las muestras con su propio reloj, y en el modo sin altavoces ese reloj se sustituye por el monótono, con el mismo código para detectar cortes. Esa llamada de la tarjeta no puede esperar a nada: dentro de ella el reproductor no escribe en el registro ni recorre la lista de segmentos; los eventos se registran desde el hilo que los reparte. Si la salida no se puede abrir, la sesión termina con `failed` en vez de quedarse sin sonar.

**En la versión nativa, el sonido se elige al compilar.** El enlace de Go a PortAudio (`github.com/gordonklaus/portaudio`) necesita cgo y la biblioteca de C instalada, así que solo entra al compilar `dtn` con `-tags portaudio` (`CGO_ENABLED=1 go build -tags portaudio ./cmd/dtn`). Sin esa etiqueta, `dtn play` solo funciona con `--headless` y sin ella responde `Unavailable`. Así las imágenes de los nodos se siguen compilando con `CGO_ENABLED=0` sobre Alpine y las pruebas no necesitan tarjeta de sonido ni PortAudio. Se descartó escribir el enlace a mano con cgo: es la misma biblioteca de C con más código propio que mantener.

**Una goroutine escribe en la tarjeta, con 200 ms en cola.** La tarjeta no llama a la sesión desde su propio hilo, como en el prototipo: una goroutine pide 20 ms a la sesión y los escribe, y la escritura espera mientras la cola de la tarjeta está llena. El ritmo sigue siendo el de la tarjeta, y un corte se mide igual, pero suena hasta 200 ms después de que la sesión lo registre. Con la llamada desde el hilo de la tarjeta, la música se trababa en macOS aunque las muestras eran correctas. La causa eran las pausas del recolector de memoria de Go: cada llamada tenía solo 27 ms de margen, y con el recolector apagado dejaba de trabarse. Se descartó dar más margen a la misma llamada, porque seguiría expuesta a esas pausas.

**Lo que se oye y lo que se mide no coinciden del todo en la versión nativa.** Un corte se oye hasta 200 ms después de medirse. Un hueco causado por la propia tarjeta o por el sistema se oye, pero no cuenta como corte: `dtn` lo anota en su registro, para no confundirlo con un fallo de los almacenes.

---

## Cuánto audio se pide por adelantado

### El problema

Pedir un fragmento justo cuando se necesita detiene la reproducción en cada petición. Hay que pedir por adelantado, pero de forma acotada, porque pedir sin límite satura a los almacenes.

### Posibles soluciones

**Un fragmento cada vez:** cada lectura detiene la reproducción. Es el error de esperar el resultado de cada petición remota justo después de enviarla.

**Ventana deslizante de K fragmentos:** mientras suena uno, los siguientes ya vienen en camino. Pero el riesgo de corte depende del tiempo de audio en el búfer, no del número de fragmentos.

**Ventana deslizante medida en segundos de audio:** protege siempre el mismo tiempo, sea cual sea la duración de los fragmentos. Requiere conocer la duración de cada uno.

**Descargar todo antes de empezar:** sin cortes, pero no es streaming.

### Decisión

**Ventana deslizante medida en segundos de audio.**

- El cliente mantiene pedidos o recibidos los fragmentos necesarios para cubrir `DTN_BUFFER_SECONDS` de audio por delante del punto de reproducción. Ese límite es también su forma de contrapresión: nunca hay más peticiones en vuelo que las que cubren la ventana.
- Empieza a sonar cuando tiene `DTN_PREROLL_SECONDS` de audio recibido.
- La duración de cada fragmento se lee del manifiesto.
- Los fragmentos llegan en cualquier orden y se recogen según terminan. El decodificador solo recibe el siguiente en orden.

---

## De qué réplica se lee

### El problema

Cada fragmento tiene N réplicas. Elegir mal significa esperar a un almacén lento o caído mientras el búfer se vacía. La latencia de cola, la de las peticiones más lentas, decide si hay cortes.

### Posibles soluciones

**La primera del orden, evitando las que fallaron:** simple, pero ante un almacén lento se tarda un plazo completo en reaccionar.

**Una al azar:** reparte la carga, pero no mejora la anterior ante fallos.

**Pedir siempre a dos réplicas y usar la primera respuesta:** un fallo no cuesta nada, pero duplica todas las lecturas.

**Peticiones duplicadas diferidas, con cancelación** (*hedged requests*): se pide a una réplica y, si no responde tras un retraso corto, también a otra. Se usa la primera respuesta y se cancela la otra. Obtiene casi todo el beneficio de duplicar con muy poca carga extra, pero requiere estimar la latencia normal.

**La réplica que respondió más rápido últimamente:** se adapta a almacenes lentos, pero reacciona tarde a un fallo repentino.

**La réplica con menos peticiones en curso de este cliente:** reparte la carga entre las réplicas y evita a la que ya está ocupada. Por sí sola no reacciona antes ante un fallo.

Elegir siempre la primera del orden tiene además un coste de carga: todas las lecturas de una pista muy escuchada van a los mismos almacenes, mientras sus otras réplicas no hacen nada. Con varios clientes escuchando la misma pista se comprobó en el experimento E2.

### Decisión

**Peticiones duplicadas diferidas, con cancelación, empezando por la réplica con menos peticiones en curso.**

1. Las candidatas son los N primeros almacenes no sospechosos del orden de colocación. Se pide el fragmento a la que tiene menos peticiones en curso de este cliente; a igualdad, a la primera del orden.
2. Si no responde tras un retraso **d**, se pide también a la siguiente candidata, con la misma regla.
3. Se usa la primera respuesta válida. En la versión nativa, la otra petición no se cancela en el acto: se la deja hasta que venza su plazo de sospecha, y si no ha respondido, el almacén pasa a sospechoso y entonces se cancela. Cancelándola enseguida, un almacén colgado no llegaría a ser sospechoso mientras la duplicación ganara antes de su plazo: se le seguiría preguntando y gastando presupuesto. Mientras está pendiente cuenta como petición en curso, así que las lecturas siguientes prefieren otra réplica. El coste es que una réplica lenta pero viva termina de enviar un fragmento que ya no se necesita. El prototipo la cancela en el acto. En ningún caso hay nada que deshacer: leer no tiene efectos.
4. **d** se calcula a partir de la latencia observada (ver «Cómo se detecta que un almacén falla»), con un mínimo de `DTN_HEDGE_MIN_MS`. Sin el mínimo, al arrancar una reproducción, cuando todavía no hay estimación y llegan muchas peticiones a la vez, se duplica de más; E1 y E2 lo midieron, y la duplicación crecía con el número de clientes. Fijar `DTN_HEDGE_DELAY_MS=0` equivale a pedir siempre a dos réplicas.
5. Si fallan las candidatas, se sigue bajando por el orden (ver «Qué hace el reproductor cuando una lectura falla»).

En la medición original de las peticiones duplicadas sobre BigTable, duplicar tras 10 ms de espera redujo el percentil 99,9 de latencia de 1800 ms a 74 ms, con solo un 2 % más de peticiones.

**En el prototipo** se empieza siempre por el primer almacén no sospechoso del orden, y no hay mínimo para **d**.

---

## Cómo se detecta que un almacén falla

### El problema

Una lectura puede fallar porque el almacén murió o porque está vivo pero no responde a tiempo. Desde fuera no siempre se pueden distinguir: un plazo vencido es una decisión local, no la prueba de un hecho remoto. Detectar fallos es, en el fondo, sospechar.

### Posibles soluciones

**Solo los avisos de muerte del entorno de ejecución:** sin configuración, pero con un almacén lento la reproducción espera indefinidamente.

**Avisos de muerte y plazo fijo:** cubre los dos casos, pero un valor fijo es demasiado largo cuando todo va bien y puede ser demasiado corto bajo carga.

**Avisos de muerte y detector adaptativo, con sospecha y readmisión:** los plazos se ajustan a la latencia real de cada almacén, y un almacén lento que se recupera vuelve a usarse. Requiere mantener estimaciones por almacén.

### Decisión

**Avisos de muerte y detector adaptativo, con sospecha y readmisión.**

- **Estimación por almacén** con el método de Jacobson y Karels, el de las retransmisiones de TCP: una media suavizada (SRTT) y una desviación suavizada (RTTVAR) de los tiempos de respuesta.
- **Retraso de duplicación:** d = SRTT + 2·RTTVAR, aproximadamente el percentil 95 de la latencia normal.
- **Plazo de sospecha:** SRTT + 4·RTTVAR, acotado entre `DTN_TIMEOUT_MIN_MS` y `DTN_TIMEOUT_MAX_MS`. Un almacén que lo supera, o cuya petición falla porque murió, pasa a **sospechoso** y deja de ser la réplica preferida.
- **Readmisión:** un almacén sospechoso recibe periódicamente una petición de prueba y vuelve a la lista normal si responde dentro del plazo.
- **Reloj:** todas las duraciones se miden con un reloj monótono, que no salta cuando se corrige la hora del sistema.
- **Sin avisos de muerte** en la versión nativa: no hay ningún proceso padre común que vea morir a un almacén. Un almacén caído se manifiesta como conexión rechazada, conexión cortada o plazo vencido, y las tres cuentan como fallo para el detector.

Los valores se ajustarán con experimentos, no por elección a priori.

**Sospechar no es dar por perdido.** La sospecha es una decisión local, rápida y reversible de cada cliente sobre el camino que usa para leer, y solo cambia a quién pide primero. Dar un almacén por **perdido**, para reponer sus réplicas en otros (ver «Cómo se recupera la redundancia perdida»), es otra decisión, lenta y conservadora, porque mueve datos:

- Cada almacén sondea periódicamente a los demás con `ping`, cada `DTN_PROBE_INTERVAL_SECONDS`. La respuesta trae el identificador del arranque: si ha cambiado, el almacén se reinició entre dos sondeos, aunque haya vuelto con el disco vacío, y se adelanta la ronda de reparación.
- Un almacén que lleva `DTN_STORE_LOST_SECONDS` sin responder a ningún sondeo se da por perdido.
- Cada almacén decide por su cuenta, con sus propios sondeos. Dos almacenes pueden no estar de acuerdo durante un tiempo, por ejemplo durante una partición, y el diseño lo admite porque reponer es idempotente (ver «Qué pasa durante una partición»).

**En el prototipo** los avisos de muerte los da Ray cuando muere el proceso de un actor, y quien da a un almacén por perdido es el agente de reparación, con la misma regla.

---

## Qué hace el reproductor cuando una lectura falla

### El problema

Cuando una réplica falla hay que decidir cuánto insistir y cómo, sin entregar nunca datos incorrectos (seguridad) y sin rendirse antes de tiempo (vivacidad). Reintentar sin control puede convertir un fallo parcial en uno total: muchos clientes reintentando a la vez saturan a un almacén que intenta recuperarse.

### Posibles soluciones

**Otra réplica y, si también falla, detenerse:** nunca entrega datos incorrectos, pero se rinde aunque el problema sea pasajero y quede audio en el búfer.

**Saltarse el fragmento:** la reproducción no se para, pero queda un hueco y se entrega una pista distinta de la original.

**Reintentar el mismo almacén sin espera:** sirve para fallos muy breves, pero si está caído multiplica la carga sin resultado.

**Otra réplica, luego reintentos con espera exponencial y variación aleatoria dentro del margen del búfer, espera si se vacía y un límite total:** aprovecha todo el margen antes de cortar, se reanuda sola y solo se rinde tras un límite declarado.

### Decisión

**Otra réplica, reintentos con espera exponencial y variación aleatoria (*jitter*) dentro del margen del búfer, espera si se vacía y límite total.**

1. **Integridad:** el cliente comprueba el hash de cada fragmento recibido. Si no coincide, lo trata como `Corrupt`, marca el almacén como sospechoso y usa otra réplica.
2. **Otras réplicas:** si fallan las dos primeras, el cliente sigue bajando por el orden de colocación.
3. **Reintentos:** si todas fallan, reintenta con espera exponencial y variación aleatoria mientras quede audio en el búfer: la primera espera es `DTN_RETRY_FIRST_MS`, se duplica en cada reintento hasta `DTN_RETRY_MAX_MS`, y cada una se multiplica por un factor al azar entre 0,5 y 1 para que varios clientes no reintenten a la vez.
4. **Corte:** si el búfer se vacía, la reproducción se detiene a esperar, el corte se registra y se reanuda sola en cuanto llega el fragmento. No es la pausa que pide el usuario (`pause()`), que no cuenta como corte.
5. **Límite total:** si pasan `DTN_GIVE_UP_SECONDS` sin conseguir el fragmento, la reproducción termina con `Unavailable`. Cada intento dura como mucho `DTN_READ_ATTEMPT_SECONDS`, para que una lectura atascada en almacenes que no responden se repita cuando vuelvan.
6. **Fragmento perdido:** si la lectura responde `NotFound` (ningún almacén lo tiene y respondieron suficientes para afirmarlo; ver «Cuándo se responde «no existe» y cuándo «no disponible»»), la reproducción termina enseguida con `NotFound`. Esperar no puede arreglarlo, y esperar `DTN_GIVE_UP_SECONDS` solo retrasaría el error.
7. **Nunca se salta un fragmento.**

Reintentar una lectura es seguro: leer es idempotente, así que una petición repetida o una respuesta tardía no duplica ningún efecto. Las respuestas tardías se descartan.

### Condición para que una caída no produzca cortes

```text
retraso de duplicación (d) + tiempo de lectura de otra réplica  <  audio en el búfer
```

Con peticiones duplicadas, el cambio de fuente cuesta del orden de d (decenas de milisegundos), muy por debajo de los segundos de búfer. Por tanto, la predicción es que **matar el almacén que está sirviendo una pista no produce ningún corte**.

Comprobado en el experimento E1 (`docs/experiments/E1-caida-de-una-fuente.md`): con 1 o 2 almacenes caídos, reiniciados o colgados durante la reproducción, 0 cortes en 25 ejecuciones y audio idéntico byte a byte; el cambio de fuente costó entre 2 y 25 ms. Con las 3 réplicas de un segmento perdidas, la reproducción terminó con `Unavailable` a los `DTN_GIVE_UP_SECONDS`, sin saltar nada.

| Tipo | Declaración |
|---|---|
| Corrección | El audio entregado al decodificador es idéntico byte a byte a la versión guardada al subir, o la reproducción termina con un error. Nunca se entrega un fragmento corrupto ni se salta uno. |
| Objetivo | Con como mucho 2 almacenes caídos, la reproducción no tiene cortes, siempre que se cumpla la condición anterior. |
| Límite | Si ninguna réplica de un fragmento responde durante `DTN_GIVE_UP_SECONDS`, la reproducción termina con `Unavailable`. |
| Límite | Si un fragmento no existe en ningún almacén, la reproducción termina enseguida con `NotFound`. |

---

## Cómo guarda un almacén sus objetos

### El problema

Un almacén solo debe confirmar una escritura cuando el dato sobreviva a los fallos que el sistema declara tolerar. Si confirma antes, la réplica confirmada puede no existir tras una caída. El punto de durabilidad tiene que ir antes del punto de confirmación.

### Posibles soluciones

**En memoria:** rápido, pero toda caída pierde de forma permanente las réplicas de ese almacén.

**En disco, sin forzar la escritura:** sobrevive a la mayoría de reinicios, pero puede confirmar datos que el sistema operativo aún no ha escrito.

**En disco, un archivo por objeto, escrito de forma atómica y forzado antes de confirmar:** «confirmado» significa «sobrevive a un reinicio», y un archivo nunca queda escrito a medias. Cada escritura espera al disco.

**Base de datos embebida:** útil para datos con estructura, pero no aporta nada para objetos inmutables identificados por su hash.

### Decisión

**En disco, un archivo por objeto, escrito de forma atómica y forzado antes de confirmar.**

1. El objeto se escribe en un archivo temporal del mismo directorio y se fuerza con `fsync`.
2. Se renombra al nombre definitivo (su SHA-256) y se fuerza el directorio con `fsync`.
3. Solo entonces el almacén confirma.
4. Cada almacén usa su propia carpeta de datos, `DTN_DATA_DIR`: en la versión nativa, el volumen de su nodo; en el prototipo, un subdirectorio de una carpeta común.

El renombrado es atómico, así que un objeto existe completo o no existe. Dos escrituras simultáneas del mismo objeto tienen el mismo contenido y dejan un único archivo.

| Tipo | Declaración |
|---|---|
| Corrección | Toda escritura confirmada por un almacén sobrevive a la caída y el reinicio de su proceso. |
| Supuesto | El disco respeta `fsync`. Los volúmenes de todos los nodos están en el mismo disco físico, así que un fallo de ese disco los afecta a todos. |

---

## Qué pasa cuando un almacén cae y vuelve

### El problema

Cada escenario de fallo necesita una historia de recuperación. Un almacén caído puede volver con lo que tenía en disco (*crash-recovery*), pero no con lo que se escribió mientras estaba caído.

### Posibles soluciones

**Lo que cae no vuelve** (*crash-stop*): nada que gestionar, pero el sistema pierde capacidad con cada caída.

**Reinicio automático con el mismo nombre lógico, reconstruyendo su estado desde el disco.** El almacén vuelve solo y con sus datos. Falta decidir quién lo relanza:

- **un supervisor propio en cada nodo**, que arranca el almacén, espera a que termine y lo vuelve a arrancar: explícito y bajo control del sistema;
- **la política de reinicio del gestor de contenedores o del sistema operativo:** sin código, pero la decisión de cuándo y cómo relanzar queda fuera del sistema y no se puede registrar ni explicar desde él;
- **nadie dentro del nodo:** solo la reparación, que copia sus réplicas en otros almacenes. Cada caída breve obligaría a copiar todo lo que guardaba, en vez de releerlo del disco.

### Decisión

**Reinicio automático con el mismo nombre lógico, por un supervisor propio en cada nodo, reconstruyendo el índice desde el disco.**

- **Supervisor.** Es el primer proceso del nodo. Arranca el almacén, espera a que termine y lo relanza con una espera creciente entre intentos (de `DTN_RESTART_FIRST_MS` a `DTN_RESTART_MAX_MS`), que vuelve al mínimo cuando el almacén lleva un rato en marcha. Registra cada caída con su causa y cada arranque. Si el supervisor muere, muere el nodo, y eso ya es una caída de nodo: el sistema operativo mata al almacén con él. «Un rato» es `DTN_RESTART_MAX_MS`. Si el almacén termina porque su configuración no le permite arrancar (código 2), relanzarlo no lo arreglaría: el supervisor lo registra y termina también, y el nodo queda parado a la vista. El supervisor solo ve procesos que terminan: un almacén colgado, que sigue vivo sin responder, no se relanza; lo evitan los plazos del cliente y lo repone la reparación.
- **Un solo proceso por carpeta.** Al arrancar, el almacén toma un bloqueo exclusivo (`flock`) sobre su carpeta de datos. Si otro proceso ya la tiene, termina con un error que lo dice. Así, dos procesos nunca escriben a la vez en la misma carpeta, aunque un error de despliegue monte el mismo volumen en dos nodos. El sistema operativo libera el bloqueo cuando el proceso muere, también con `kill -9`.
- El almacén reiniciado incrementa su encarnación (ver «Cómo sabe cada cliente qué almacenes existen»), recorre su directorio y reconstruye la lista de objetos que guarda. Solo responde a peticiones cuando ha terminado.
- Lo que se escribió mientras estuvo caído lo completa la reparación de réplicas.
- Un almacén reiniciado es una nueva encarnación del mismo almacén lógico. Como sus datos son inmutables, nada de lo que guardaba puede estar desactualizado: como mucho, le falta algo.
- Si el nodo entero cae, nadie lo relanza dentro del sistema: vuelve cuando se arranca su contenedor. Mientras tanto, la reparación da al almacén por perdido y repone sus réplicas en los demás.

**En el prototipo** quien relanza es Ray (`max_restarts`), y lo que impide dos almacenes con el mismo nombre es su registro de actores.

---

## Cómo se recupera la redundancia perdida

### El problema

Tras una caída, los objetos de ese almacén quedan con menos réplicas de las debidas. Si no se reponen, cada caída acerca el sistema al límite en que se pierden datos. La recuperación forma parte de la corrección de la replicación.

### Posibles soluciones

**Sin reposición:** nada que construir, pero la redundancia se va perdiendo.

**Reparación al leer:** el lector repone una réplica cuando la echa en falta. Solo repara lo que alguien lee y añade escrituras al camino de la reproducción.

**Traspaso con aviso** (*hinted handoff*): el almacén sustituto guarda la réplica y la devuelve al original cuando vuelve. Con rendezvous hashing no hace falta, porque el lector sigue el orden y encuentra la réplica en el sustituto.

**Anti-entropía periódica comparando inventarios:** se compara qué guarda cada almacén y repone lo que falte. Repara todo, se lea o no, sin tocar el camino de la reproducción.

**Anti-entropía con árboles de Merkle:** detecta diferencias intercambiando muy pocos datos. Solo compensa con volúmenes enormes; con listas de identificadores basta.

Además hay que decidir **quién** repara. El objetivo es que el sistema vuelva solo a su redundancia con dos componentes caídos, sean los que sean:

**Un agente de reparación único, relanzado si cae.** Simple, y una sola vista de todo el sistema. Pero su nodo puede ser uno de los dos caídos: con su nodo y otro almacén caídos, nada se repone hasta que su nodo vuelve.

**Varios agentes, con uno elegido como responsable.** Sobrevive a la caída de cualquiera, pero elegir responsable exige acuerdo entre ellos (*leases* o consenso), y la reparación no necesita exclusividad: copiar un objeto inmutable dos veces no hace daño.

**La reparación dentro de cada almacén.** Cada almacén ejecuta la misma ronda de reparación con su propia vista del sistema. Mientras quede un almacén vivo, hay quien repare, sin ningún componente adicional. Cuesta más tráfico, porque cada almacén pide inventarios a los demás, lo que con pocos almacenes es irrelevante.

### Decisión

**Anti-entropía periódica comparando inventarios, ejecutada por cada almacén.**

1. Cada `DTN_REPAIR_INTERVAL_SECONDS`, con un desfase aleatorio para que no coincidan todos, cuando detecta que otro almacén cayó o volvió, y cuando uno lleva `DTN_STORE_LOST_SECONDS` sin responder, el almacén pide a cada uno de los demás, en una sola petición (`survey`), su inventario, sus manifiestos y sus lápidas. Es una sola petición, y no dos seguidas con un plazo común, porque un almacén colgado, que no responde nunca, agotaría el plazo en la primera y la segunda no recibiría respuesta de ninguno: el agente creería que no responde nadie y no repararía nada. Con una, el almacén colgado solo se deja fuera a sí mismo. Se comprobó congelando un almacén con `SIGSTOP`: los otros cuatro cuentan y la réplica que les falta se repone.
2. Para cada objeto que guarda calcula el orden de colocación.
3. **Solo repara los objetos de los que es responsable:** aquellos en los que es el primer almacén vivo del orden entre los que tienen una copia. Así, normalmente un solo almacén repara cada objeto, sin acordarlo con nadie. Si dos se creen responsables, porque sus vistas difieren, los dos copian, y el resultado es el mismo. **Si el responsable no lo consigue, lo releva el siguiente.** Un almacén con la red muy lenta responde a los demás, así que nadie lo da por perdido, pero sus copias pueden agotar el plazo ronda tras ronda. Por eso cada almacén recuerda desde cuándo ve incompleto cada objeto que guarda: si pasan dos periodos de reparación y sigue igual, lo copia también el segundo que lo tiene; a los cuatro, el tercero. No hace falta acordarlo: si el responsable lo consigue a la vez, el resultado es el mismo. Se descartó que el responsable avisara de que no puede, porque el aviso viaja por la misma red que falla.
4. Si un objeto del que es responsable tiene menos de N réplicas, lo copia, comprobando su hash, en el primer almacén vivo del orden que no lo tenga. Las lápidas son la excepción: se copian a todos los almacenes vivos que no las tengan (ver «Cómo se retira una pista»).
5. Un almacén que deja de responder no se da por perdido enseguida. Hasta que lleva `DTN_STORE_LOST_SECONDS` sin responder, siguen contando las réplicas de su último inventario; pasado ese plazo, se da por perdido y sus objetos se reponen en los siguientes del orden. Así, un almacén que se reinicia o vuelve tras una caída breve no provoca ninguna copia: sin el plazo, unos segundos de silencio copiaban todo lo que guardaba, una fracción N / S de todo el sistema, y esas copias quedaban de sobra cuando volvía. Lo escrito en el almacén después de su último inventario se repone en el acto, porque no se sabe si lo tiene. De un almacén que nunca se vio responder, porque quien repara arrancó después, no hay inventario: hasta que se dé por perdido se supone que guarda los objetos que le tocan por colocación. Reponerlos en el acto haría que cada arranque del sistema, en el que los primeros almacenes todavía no ven a los demás, volviera a copiarlo todo.
6. No repone los objetos sin uso (ver «Qué se hace con los objetos que nadie usa»), salvo que algún almacén no haya respondido: entonces no puede saber qué objetos se usan y los repone todos. Si repusiera los objetos sin uso, cada ronda devolvería, con antigüedad nueva, las copias que la limpieza acaba de borrar, y nunca desaparecerían.
7. **Copias de más.** Un objeto puede acabar con más de N copias: tras una partición en la que cada lado dio al otro por perdido y repuso, o cuando vuelve un almacén que ya se había dado por perdido. Un almacén borra su copia de un objeto si no está entre los N primeros almacenes vivos del orden, esos N tienen el objeto, respondieron todos los almacenes y su copia tiene más de `DTN_GC_GRACE_SECONDS` de antigüedad, con el mismo borrado condicional que la limpieza (ver «Cómo borra un almacén un objeto sin uso»). Las lápidas no se recortan, porque van a todos.
8. Primero se reponen los objetos con menos réplicas, que son los que están más cerca de perderse. A un almacén saturado se le vuelve a pedir con espera exponencial; si uno falla de otra forma, no se le envía nada más hasta la ronda siguiente.
9. Escribir un objeto inmutable es idempotente, así que pueden reparar varios almacenes a la vez, o un almacén y una subida, sin coordinarse.

La reparación no está en el camino de las lecturas: aunque falle en un almacén, el servicio sigue, y los demás almacenes reparan.

| Tipo | Declaración |
|---|---|
| Objetivo | Tras perderse un almacén, cada objeto vuelve a tener N réplicas en como mucho `DTN_STORE_LOST_SECONDS` más dos periodos de reparación, si quedan almacenes vivos suficientes. |
| Objetivo | Con dos componentes caídos cualesquiera, quedan almacenes vivos que reparan: no hay ningún proceso de reparación del que dependa la recuperación. |
| Límite | Mientras un almacén calla sin darse por perdido, los objetos que guarda tienen una réplica menos: aguantan una caída más, no dos. |
| Objetivo | Si el almacén que debe hacer una copia está vivo pero no lo consigue, la hace otro que tenga el objeto, como mucho unos cuatro periodos de reparación después de verlo incompleto. |
| Límite | El relevo cambia quién envía la copia, no quién la recibe: si el que no lo consigue es el almacén de destino, la copia se reintenta en él hasta que pueda o se dé por perdido. |
| Límite | Mientras algún almacén no responde, no se recortan las copias de más. |
| Límite | Un objeto escrito en un sustituto porque un almacén suyo estaba caído se queda ahí cuando ese almacén vuelve: ya tiene N réplicas. La lectura lo encuentra siguiendo el orden. |
| Límite | Si quien repara se reinicia, vuelve a contar desde cero el tiempo que lleva callado cada almacén. |

**En la versión nativa**, una reposición con nodos reales: con `DTN_STORE_LOST_SECONDS` = 6 y `DTN_REPAIR_INTERVAL_SECONDS` = 4, tras matar dos nodos los tres restantes volvieron a tener los 14 objetos de una pista en unos 11 s (una sola medición, en una máquina).

**En el prototipo** repara un único agente de reparación, un actor de Ray que se reinicia igual que los almacenes. Pide los inventarios a todos los almacenes, repara todos los objetos y no recorta copias de más. Si el agente cae, el servicio sigue y solo se retrasa la reparación.

---

## Cómo se detecta la corrupción

### El problema

Un objeto puede corromperse en el disco después de guardado. Si nadie lo comprueba, el almacén lo sigue ofreciendo y la réplica cuenta como sana sin serlo.

### Posibles soluciones

**Solo comprueba el cliente:** la corrupción se descubre cuando alguien lee, y el almacén sigue ofreciendo el objeto corrupto.

**Comprobar al guardar:** nada corrupto entra, pero no se detecta la corrupción posterior.

**Comprobar al guardar, al leer y periódicamente en segundo plano** (*scrubbing*): la corrupción se detecta antes de que alguien la lea, y el objeto se repone. Leer todo periódicamente consume disco y procesador.

### Decisión

**Comprobar el hash al guardar, al leer y periódicamente.**

- **Al guardar:** si no coincide con el identificador, se rechaza con `Invalid`.
- **Al leer:** si no coincide, se responde `Corrupt`.
- **En segundo plano:** cada `DTN_SCRUB_INTERVAL_SECONDS`, el almacén recorre todo lo que guarda.
- Un objeto corrupto se aparta a cuarentena y deja de aparecer en el inventario, así que la reparación lo repone.

| Tipo | Declaración |
|---|---|
| Corrección | Un almacén nunca entrega un objeto cuyo hash no coincida con su identificador. |

---

## Cuántas peticiones atiende a la vez un almacén

### El problema

Un almacén sigue siendo un programa concurrente normal. Si atiende una petición cada vez, una lectura lenta bloquea a todas las demás. Si atiende sin límite, se satura. El límite de concurrencia forma parte del contrato del servicio.

### Posibles soluciones

**Una petición cada vez:** sin problemas de concurrencia, pero una petición lenta bloquea las demás.

**Varios hilos con un máximo fijo:** varias peticiones avanzan a la vez y el límite actúa como contrapresión. El estado compartido (el índice) necesita protección con un cerrojo.

**Una sola tarea con entrada y salida asíncrona:** muchas peticiones con poco coste cada una, pero exige operaciones de disco asíncronas, menos directas que los hilos para archivos en Python.

### Decisión

**Varias peticiones a la vez, con un máximo de `DTN_STORE_CONCURRENCY` simultáneas.**

- Leer objetos inmutables es seguro desde varias tareas a la vez.
- El índice en memoria se protege con un cerrojo, que nunca se mantiene durante una llamada remota.
- **El trabajo de fondo tiene su propio límite.** La reparación, la limpieza y la comprobación de integridad en segundo plano ocupan como mucho `DTN_BACKGROUND_CONCURRENCY` peticiones, menos que el máximo total, y las copias que piden otros almacenes al reparar cuentan como trabajo de fondo. Así, una reparación grande después de perder un nodo nunca deja sin sitio a las lecturas de una reproducción, que son las que tienen plazo.

- **`ping` no cuenta para el límite.** Es barato y es lo que usan los sondeos para decidir si un almacén está vivo: un almacén ocupado no está caído, y rechazar el sondeo por saturación acabaría dándolo por perdido y reponiendo sus réplicas en otros, justo cuando el sistema está más cargado.

En la versión nativa cada petición es una tarea ligera de Go, y el límite es un semáforo que se comprueba antes de empezar. **En el prototipo** el almacén es un actor de Ray con varios hilos, la entrada y salida de disco libera el bloqueo global de Python, y no hay límite aparte para el trabajo de fondo.

---

## Qué hace un almacén cuando está al máximo de peticiones

### El problema

Un almacén atiende como mucho `DTN_STORE_CONCURRENCY` peticiones a la vez. Hay que decidir qué pasa con la siguiente.

### Posibles soluciones

**Ponerla en cola.** No se rechaza nada, pero la cola puede crecer sin límite, y el cliente no distingue un almacén saturado de uno lento: espera hasta que vence su plazo.

**Cola acotada, y rechazar cuando se llena.** Absorbe ráfagas cortas, pero añade un parámetro más y sigue haciendo esperar.

**Rechazar en el acto con `Unavailable`.** El cliente se entera enseguida y pide a otra réplica, que es lo que ya hace ante cualquier fallo. La carga se reparte sola entre réplicas.

### Decisión

**Rechazar en el acto con `Unavailable`, indicando que el motivo es saturación.** Un rechazo por saturación no cuenta como fallo para el detector: el almacén está vivo y responde rápido. Qué hace el cliente depende de la operación:

- **Al leer**, pide a otra réplica y, si reintenta en el mismo almacén, lo hace con espera exponencial (ver «Qué hace el reproductor cuando una lectura falla»).
- **Al escribir**, reintenta el mismo almacén con espera exponencial, y solo pasa al siguiente del orden si el almacén está caído o es sospechoso. Si escribiera en otro, la réplica quedaría fuera de su sitio: cada lectura posterior preguntaría primero a un almacén que no la tiene, y la reparación no lo corregiría, porque el objeto ya tiene N réplicas.

**Presupuesto de reintentos.** Rechazar en el acto evita colas, pero si cada rechazo o cada fallo se convierte en otro intento, los reintentos de muchos clientes pueden mantener saturado a un almacén que ya se recuperaba (amplificación). Por eso, además de la espera exponencial con variación aleatoria:

- cada cliente lleva un presupuesto: los reintentos y las peticiones duplicadas no pueden superar `DTN_RETRY_BUDGET` (una fracción, por defecto 0,2) de sus peticiones de los últimos 10 s. Agotado el presupuesto, el cliente no duplica: si la réplica pedida falla, pasa a la siguiente tras una espera exponencial en vez de en el acto, y si no responde, cuando vence su plazo de sospecha. Nunca deja de probar las demás réplicas por falta de presupuesto, porque entonces una sola caída podría dar `Unavailable`;
- hay un mínimo de 10 reintentos o duplicaciones cada 10 s, sea cual sea el tráfico. Sin él, un cliente que hace una sola petición nunca podría duplicarla, y no es ese el que mantiene saturado a un almacén;
- cada evento del registro dice si es una operación lógica o un intento, para medir la amplificación: intentos enviados entre operaciones lógicas.

| Tipo | Declaración |
|---|---|
| Corrección | Un almacén nunca tiene más de `DTN_STORE_CONCURRENCY` peticiones en curso, ni más de `DTN_BACKGROUND_CONCURRENCY` de trabajo de fondo. |
| Objetivo | Los intentos de un cliente no superan sus primeras peticiones en más de la fracción `DTN_RETRY_BUDGET` más el mínimo, salvo los reintentos ya espaciados: los que esperan a un almacén saturado y los que sustituyen a una réplica que falló. |

**En el prototipo** no hay presupuesto de reintentos.

---

## Qué interfaz se ofrece

### El problema

Quien use el sistema no debe depender del entorno de ejecución ni de cómo se replican los objetos. La interfaz tiene que conservar las distinciones útiles entre errores (no es lo mismo «no existe» que «no está disponible ahora»), y el comportamiento ante fallos forma parte del contrato.

### Posibles soluciones

**Exponer directamente los nodos:** nada que construir, pero quien los usa depende del entorno de ejecución y de los detalles de replicación.

**Una biblioteca del cliente que oculte la distribución, y una interfaz interna mínima en cada almacén:** el contrato del sistema no depende de la implementación y se mantiene al cambiarla. Son dos niveles de interfaz que mantener.

### Decisión

**Una biblioteca del cliente que oculta la distribución, y una interfaz interna mínima en cada almacén.**

Biblioteca del cliente:

| Operación | Devuelve | Errores |
|---|---|---|
| `upload(file, metadata)` | Identificador de la pista | `Invalid`; `Conflict` si la pista está retirada; `Unavailable`, con resultado incierto |
| `search(query)` | Pistas encontradas, si el resultado es completo y qué almacenes no respondieron | — |
| `list()` | Igual que `search` | — |
| `play(track_id)` | Una sesión de reproducción: se arranca, se pausa y reanuda, y se detiene; da sus eventos, su estado y su resumen | `Invalid`, `NotFound`, `Unavailable` |
| `withdraw(track_id, reason, only_track)` | — | `Invalid`, `NotFound`, `Unavailable` |

**Resultado completo:** una búsqueda es completa si los almacenes que no respondieron son menos de N. Así, cada manifiesto tiene al menos una réplica entre los que sí respondieron, y el cliente puede afirmarlo sin consultar nada más. El comportamiento con almacenes inaccesibles queda así expresado en la propia interfaz.

Entre la biblioteca y el almacenamiento replicado hay una frontera, la interfaz `Cluster`: `put`, `put_everywhere`, `get`, `get_traced` y `scatter`. `get_traced` es `get` diciendo además qué almacén entregó el objeto y por qué no fue el preferido (sospechoso, error, copia dañada o petición duplicada más rápida); la reproducción lo convierte en eventos `segment_received` y `source_switch`. Cada implementación tiene la suya, que habla con los almacenes, y otra en memoria para las pruebas; la misma batería de pruebas comprueba las dos.

**Sin pasarelas.** El cliente es «inteligente»: elige él mismo a qué almacenes llamar. Se descartó poner servidores intermedios entre los clientes y los almacenes, por ejemplo para usar el sistema desde un navegador remoto: cada uno sería un salto más y un componente más que puede caer, y para no ser un punto único harían falta al menos tres iguales y sin estado. Además serían una interfaz externa nueva que el contrato no tiene.

Interfaz interna de cada almacén: `put(id, data)`, `get(id)`, `inventory()`, `search(query)`, `survey()`, `tombstones(track_id, original)`, `delete_if_older(id, seconds)` y `ping()`. `survey()` sale de «Cómo se recupera la redundancia perdida», y las dos penúltimas, de «Cómo encuentra el cliente la lápida de una pista» y «Cómo borra un almacén un objeto sin uso». La especificación de cada una está en [`contract.md`](contract.md).

La validación de metadatos y la función de búsqueda `matches(metadata, query)` son funciones puras. Cada almacén ejecuta `matches` sobre sus manifiestos, y ambas se desarrollan sin depender de cómo se guardan ni se replican los objetos.

---

## Cuándo se responde «no existe» y cuándo «no disponible»

### El problema

Reproducir y retirar empiezan buscando el manifiesto de una pista. Si ningún almacén de los que respondieron lo tiene, puede ser que la pista no exista o que sus réplicas estén justo en los almacenes que no respondieron. `NotFound` le dice a quien llama que no vuelva a intentarlo, y `Unavailable` que lo intente más tarde (principio P5). Confundirlos tiene coste en los dos sentidos.

### Posibles soluciones

**`NotFound` si no lo tiene ninguno de los que respondieron.** Con almacenes caídos, afirmaría que no existe una pista que sí existe.

**`Unavailable` si falta cualquier almacén.** Nunca se equivoca, pero con un solo almacén caído no se podría afirmar nunca que algo no existe.

**`NotFound` solo si no respondieron menos de N almacenes.** Todo manifiesto confirmado tiene N réplicas. Si faltan menos de N almacenes, alguna réplica estaba entre los que respondieron, así que la ausencia es real. Es la misma regla que decide si una búsqueda está completa (ver «Qué interfaz se ofrece»).

### Decisión

**`NotFound` solo si no respondieron menos de N almacenes. En otro caso, `Unavailable`.** Una pista retirada también da `NotFound`, indicando el motivo.

En la versión nativa, un almacén que superó su plazo de sospecha cuenta como no respondido sin esperar al plazo de la operación: si los demás bastan para afirmar que el objeto no existe, la respuesta sale en ese momento. Si no bastan, se le sigue esperando. Así, un solo almacén colgado no convierte un `NotFound` en un `Unavailable` tardío.

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho 2 almacenes caídos, nunca se responde `NotFound` para una pista confirmada y no retirada. |

---

## Cómo se usa el sistema desde fuera

### El problema

La biblioteca del cliente es la interfaz para otro programa. Para usar el sistema a mano y, sobre todo, para lanzar los experimentos desde guiones, hace falta una forma de invocar cada operación y de saber cómo terminó sin leer texto.

### Posibles soluciones

**Solo la biblioteca.** Cada experimento sería un programa propio.

**Una interfaz web.** Cómoda para una persona, pero difícil de automatizar y mucho código que no aporta nada a lo distribuido.

**Una línea de comandos, con códigos de salida por clase de error y salida en JSON.** Cualquier guion la lanza, distingue los resultados por el código de salida y procesa la salida.

### Decisión

**Una línea de comandos, `dtn`, con una orden por operación.**

| Orden | Resultado |
|---|---|
| `dtn upload FILE --title T --artist A --license L` | Imprime el identificador de la pista. |
| `dtn search TEXTO`, `dtn list` | Una línea por pista e indicación de si el resultado es completo. |
| `dtn play TRACK_ID [--headless]` | Los eventos de la sesión, uno por línea, y un resumen al final. |
| `dtn withdraw TRACK_ID --reason MOTIVO [--only-track]` | Nada si tiene éxito. |

Códigos de salida: 0 éxito (en las búsquedas, también si el resultado es incompleto, que se indica en la salida); 2 `Invalid`; 3 `NotFound`; 4 `Unavailable`; 5 `Conflict`; 6 `Forbidden` (ver «Quién puede hacer qué»); 1 cualquier otro final (un error de configuración, una operación que todavía no existe o un error del propio programa), para que un guion no lo confunda con un resultado del contrato. En `play`, el código dice cómo terminó la sesión: 0 si terminó con `finished`, el de su error si terminó con `failed`, y 130 si se detuvo con Ctrl-C, como cualquier programa interrumpido así. Toda orden admite `--json` y `-v`.

**Registro.** Cada orden añade al archivo `DTN_LOG_FILE` (por defecto `logs/dtn.log`) su configuración al arrancar y cada operación con su `op_id`, que también registran los almacenes. Así se puede seguir una operación por los registros de todos los procesos (principios P6 y P7), y la salida normal queda limpia para los guiones. Con `-v`, el registro sale además por la salida de errores. El panel web escribe en el mismo archivo. Se descartaron tres alternativas: registrar siempre por la terminal, que mezcla el registro con el resultado de cada orden; registrar solo con `-v`, que incumple «la evidencia se produce por defecto» (P7); y el archivo sin `-v`, que obliga a abrir otro terminal para verlo mientras se trabaja. Si el archivo no se puede escribir, la orden avisa y sigue: perder el registro no debe impedir la operación.

**Conexión con los almacenes.** Cada orden se conecta a los almacenes del archivo de miembros, presentando el certificado del cliente (ver «Quién puede hacer qué»), y comprueba con el saludo que son quienes dicen ser y que usan el mismo S y el mismo N (ver «Cómo sabe cada cliente qué almacenes existen»). En el prototipo se conecta a los almacenes que están en marcha en la máquina, en el espacio de nombres `DTN_RAY_NAMESPACE`. En la versión nativa, en cuanto responde el primero, los demás tienen `DTN_TIMEOUT_MIN_MS` para hacerlo: un almacén colgado no debe retrasar todas las órdenes. Los que no respondan empiezan como sospechosos, y no comprobarlos es seguro porque cada petición lleva los mismos datos y el almacén los vuelve a comprobar. Dos casos se distinguen a propósito:

- **No hay almacenes en marcha:** `Unavailable` (código 4), con el mensaje de qué hay que arrancar. Para quien usa la orden, el sistema no responde, que es lo que significa `Unavailable`. No se intentó nada, así que no hay resultado incierto. En la versión nativa, `search` y `list` son la excepción: que no haya almacenes en marcha y que ninguno sea alcanzable se ven igual desde el cliente, y una búsqueda nunca falla por falta de almacenes, así que responden una lista vacía e incompleta.
- **Error de configuración** (un valor mal escrito, un S o un N distintos de los de los almacenes, o un certificado que falta o no es válido): código 1, con la variable que falla. No es un resultado del contrato: reintentar no lo arregla, y un guion no debe confundirlo con `Unavailable`.

Ninguno de los dos casos lleva `op_id`: no llegó a empezar ninguna operación, así que no hay nada que seguir en los registros de los almacenes. El `op_id` nulo es también lo que dice que un `Unavailable` no deja un resultado incierto.

**Eventos de una reproducción:** `started` (con el tiempo hasta empezar a sonar), `segment_received` (qué almacén entregó cada segmento y cuánto tardó), `source_switch` (almacén abandonado, almacén nuevo y motivo), `stall_start` y `stall_end` (un corte y su duración), `paused` y `resumed`, `finished`, `failed` y `stopped`. El resumen final da el número de cortes, su duración total, el número de cambios de fuente y los segmentos obtenidos de cada almacén. Son los datos que necesitan los experimentos.

---

## Cómo se usa el sistema desde un navegador

### El problema

La línea de comandos sirve a los guiones y a los experimentos, pero no deja ver lo distribuido mientras ocurre: con una pista sonando, qué almacén entrega cada segmento, cuándo cambia de fuente, cuánto audio queda en el búfer. Hace falta una forma de escuchar música sin terminal y de observar y provocar fallos en vivo, sin que eso cambie lo que se mide.

### Posibles soluciones

**Un panel web local sobre el motor `play`.** El audio se reproduce y se mide en el motor, en Python, por los altavoces del ordenador; la página solo muestra y controla. Lo que se ve es lo mismo que mide la línea de comandos.

**Un reproductor dentro del navegador** (Media Source Extensions). La página pediría los segmentos y los reproduciría ella. Habría que reescribir en JavaScript la selección de réplica, las peticiones duplicadas, el búfer y la detección de cortes, y la medición de los experimentos dependería del navegador: dos implementaciones de lo mismo que pueden divergir.

**Una interfaz en la terminal** (TUI). Sin navegador, pero sin gráficos para el estado de los almacenes y los segmentos, y difícil de probar automáticamente.

### Decisión

**Un panel web local sobre el motor `play`:** `python -m dtn.panel`, con dos vistas, «Escuchar» (buscar, subir, reproducir, pausar, detener y retirar) y «Sistema» (estado de los almacenes, provocar en ellos los fallos del modelo de fallos, reparación, y la reproducción en vivo). Usa la biblioteca del cliente y `dtn.admin`, sin llamar a Ray directamente. Servidor con la biblioteca estándar de Python y una página en HTML y JavaScript sin dependencias.

- **Mismos eventos que la línea de comandos.** La página pide los eventos de la sesión con un cursor (`/api/playback?since=N`) cada 250 ms y recibe cada uno tal como lo imprime `dtn play --json`, en el mismo orden. Se eligió consultar con cursor frente a mantener una conexión abierta (Server-Sent Events o WebSocket) porque no necesita dependencias, cuatro peticiones por segundo en la propia máquina no cuestan nada, y el cursor hace imposible perder o duplicar un evento al cambiar de vista o recargar.
- **Qué almacén entregó cada segmento.** Para dibujarlo se añadió el evento `segment_received` al contrato (§ 3.3), con el almacén y la espera. También lo imprime `dtn play`, y evita que los experimentos tengan que interceptar las lecturas para saberlo, como hizo E1.
- **Un solo reproductor.** Reproducir otra pista detiene la que suena, como en una aplicación de música. Pasar de una vista a otra no la interrumpe: la sesión vive en el servidor. Se puede pausar y continuar (`pause()`/`resume()` de la sesión, contrato § 3.3); detener cierra la sesión.
- **Los fallos que se provocan son los del modelo de fallos, y solo esos.** El panel es la pantalla desde la que se comprueba si el sistema tolera lo que este documento promete, así que cada botón de un almacén corresponde a un fallo de «Modelo de fallos», con la misma orden de `dtn.admin`:
  - **`kill -9`**: caída del proceso con recuperación. Ray lo reinicia en unos 0,5 s con sus datos; el experimento E1 mostró que, sin una lectura en curso, la reproducción ni lo nota.
  - **Congelar / Reanudar** (`SIGSTOP` / `SIGCONT`): el almacén sigue vivo pero no responde, como colgado o aislado por la red. Ray no lo nota; lo descubren los plazos y las peticiones duplicadas del cliente, y aquí sí se ven los cambios de fuente. Si dura más de `DTN_STORE_LOST_SECONDS`, la reparación lo da por perdido y repone sus copias. Como un proceso congelado no puede decir su PID, se guarda junto a los datos al congelarlo, y antes de enviarle una señal se comprueba que ese PID sigue siendo un proceso de Ray.
  - **Dañar copia**: estropea en el disco la copia que guarda el almacén del próximo segmento que serviría, cambiando un byte. Al leerla, el almacén responde `Corrupt`, la aparta a cuarentena y el cliente la pide a otra réplica.

  No hay botón para que un almacén desaparezca para siempre: los almacenes se reinician sin límite, así que esa caída no existe en este despliegue. La que más se le parece, un almacén que lleva mucho tiempo sin responder, se provoca congelándolo. Cada fallo provocado queda en el registro del panel con su hora (principio P8). Al arrancar, el panel escribe en el registro toda su configuración (P6), y registra la llegada y la respuesta de cada orden (P7); las consultas que la página repite cada pocos segundos solo en el nivel de depuración, para no ahogar el resto. Se resalta el almacén vivo que va a servir más segmentos pendientes de la pista que suena: para cada uno, el primero que responde en su orden de colocación. No el preferido: uno que no responde sigue siendo el preferido de sus segmentos, porque la colocación no cambia, pero no sirve ninguno.
- **Solo esta máquina.** El panel puede provocar fallos en los almacenes, así que:
  - escucha solo en `127.0.0.1` y rechaza cualquier dirección que no sea de bucle local;
  - rechaza una cabecera `Host` que no sea `127.0.0.1` o `localhost`, para que una página que apunte su propio nombre a esta máquina (*DNS rebinding*) no pueda leerlo;
  - exige la cabecera `X-DTN-Panel` en toda orden. Un formulario o un enlace de otra web no pueden enviarla, y para enviarla con JavaScript el navegador pediría permiso, que el panel nunca da (no responde con cabeceras CORS);
  - la página solo ejecuta su propio JavaScript (`Content-Security-Policy`).
- **Retirar no puede hacerse por accidente:** pide el motivo y una segunda confirmación.

| Tipo | Declaración |
|---|---|
| Corrección | Los eventos que muestra la página son los de la sesión, en orden y con el mismo contenido que `dtn play --json`. |
| Corrección | Detener una reproducción desde el panel libera el decodificador y la salida de audio, y deja el resumen. |
| Supuesto | Quien tiene acceso a la propia máquina es de confianza: el panel no tiene usuarios ni contraseñas. |
| Límite | Una sola reproducción a la vez por panel. |

La guía de uso, con un recorrido para demostrar cada fallo, está en `docs/panel.md`.

Comprobado con los almacenes reales y un navegador: con una pista sonando, congelar el almacén resaltado produjo cambios de fuente por petición duplicada y ningún corte; al reanudarlo volvió a servir; y dañar su copia de un segmento produjo un cambio de fuente con motivo `corrupt`. La pista terminó entera y sin cortes, y cada fallo quedó en el registro del panel.

### El panel de la versión nativa

La orden `dtn panel` sirve la misma página, con las mismas reglas de «Solo esta máquina». Se diferencia en cuatro cosas:

- **Usa el certificado que cada operación necesita.** Un certificado tiene un solo papel, y ningún papel permite subir y retirar a la vez (ver «Quién puede hacer qué»). El panel puede recibir varios: sube con el de `uploader` y retira con el de `curator`. La página solo muestra las operaciones que permiten los certificados recibidos, y los almacenes lo comprueban en cada petición. Se descartaron dos alternativas: un papel que lo permita todo, porque quien solo necesita subir podría también retirar, y un panel por papel, porque obliga a trabajar con varias ventanas.
- **Provoca fallos solo si se le pide al arrancar.** Con `--faults deploy/cluster.sh`, la página tiene botones para apagar y encender nodos, colgar o matar un almacén, aislarlo de la red, ralentizarlo, dañar una copia y vaciar un disco. El panel no sabe provocar ninguno: ejecuta la orden de `cluster.sh` que ya existe, así que un fallo es el mismo desde el panel que desde la terminal y queda en el mismo registro. Sin esa opción, el panel es un cliente más. Se descartó que los almacenes aceptaran órdenes de fallo por la red: cualquiera con el certificado adecuado podría tumbarlos, y un nodo apagado no puede recibir la orden de encenderse. A cambio, mientras el panel esté abierto con esa opción, quien use la máquina puede apagar nodos desde el navegador.
- **Una orden de reproducir sustituye a la anterior, aunque esta todavía se esté abriendo.** Abrir una pista puede tardar unos 2 s si un almacén no contesta, y en ese tiempo puede llegar otra orden. Lo mismo vale para detener.
- **El sonido depende de cómo se compile `dtn`** (ver «Salida de audio»). Sin altavoces, reproduce con el mismo reloj que `--headless`, así que los cortes se miden igual.

---

## Cuánto puede durar una operación

### El problema

Una operación que nunca termina no es «lenta»: es un fallo que no se ve. Además, la limpieza de objetos sin uso supone que toda subida termina antes de `DTN_GC_GRACE_SECONDS` (ver «Qué se hace con los objetos que nadie usa»), y eso solo se puede asegurar si las subidas tienen un tamaño y una duración acotados.

### Posibles soluciones

**Sin plazo total.** Solo cuentan los plazos de cada petición a un almacén, pero una operación con muchos reintentos puede durar sin límite.

**Un plazo total por operación, configurable, y un tamaño máximo de subida.** Toda operación termina, y el supuesto de la limpieza se puede justificar.

### Decisión

**Plazo total configurable por operación y límites de subida.**

- Al agotarse el plazo total, la operación termina con `Unavailable`, que en las escrituras significa resultado incierto.
- Una subida admite como mucho `DTN_MAX_UPLOAD_SECONDS` de audio y `DTN_MAX_UPLOAD_BYTES` de archivo. Si los supera, se rechaza con `Invalid`.
- `title` y `artist` tienen como mucho 200 caracteres.

| Tipo | Declaración |
|---|---|
| Objetivo | Toda operación termina en como mucho su plazo total. |
| Supuesto | `DTN_UPLOAD_TIMEOUT_SECONDS` es mucho menor que `DTN_GC_GRACE_SECONDS`. |

---

## Cómo se escribe durante una subida

### El problema

Una pista larga tiene cientos de segmentos. Escribirlos uno detrás de otro hace la subida lenta, y escribirlos todos a la vez satura a los almacenes.

### Posibles soluciones

**Uno detrás de otro:** simple, pero la subida tarda la suma de todas las escrituras.

**Todos a la vez, sin límite:** lo más rápido con pocos segmentos, pero satura a los almacenes con pistas largas.

**En paralelo, con un máximo de escrituras simultáneas:** rápido sin saturar.

### Decisión

**En paralelo, con un máximo de `DTN_UPLOAD_PARALLELISM` escrituras simultáneas.** Cada escritura en un almacén tiene un plazo que depende del tamaño del objeto: el plazo adaptativo de la lectura más el tiempo que tardaría en escribirse a `DTN_MIN_WRITE_MBPS`, contando el disco y la red. Si lo supera, el almacén pasa a sospechoso y la réplica se escribe también en el siguiente del orden; la escritura lenta sigue en curso y cuenta si termina antes. Un plazo fijo sospecharía de todos los almacenes con los objetos grandes, o esperaría demasiado con los pequeños: un almacén vivo pero colgado detendría la subida hasta su plazo total. La reparación usa el mismo plazo al copiar. El manifiesto se escribe solo cuando todo lo demás está confirmado.

---

## Qué se hace con los objetos que nadie usa

### El problema

Los objetos de una pista retirada, o de una subida abandonada, ocupan espacio indefinidamente. Pero borrarlos no es trivial: como los objetos se identifican por su contenido, dos pistas pueden compartir segmentos (por ejemplo, el mismo audio subido con metadatos distintos), y durante una subida hay segmentos que todavía no tienen manifiesto.

### Posibles soluciones

**Conservarlo todo:** nunca se borra nada por error, pero el espacio crece sin límite.

**Borrar los segmentos al retirar la pista:** inmediato, pero rompe las pistas que compartan segmentos.

**Contar referencias:** borra en cuanto un objeto deja de usarse, pero el contador es estado que cambia y tendría que estar replicado.

**Marcar y barrer, con periodo de gracia:** solo borra lo que ninguna pista vigente usa, sin estado replicado. El periodo de gracia protege las subidas en curso. Un objeto sin uso tarda en borrarse al menos ese periodo.

### Decisión

**Marcar y barrer, con periodo de gracia.**

1. En cada ronda de reparación, el almacén marca todo objeto referenciado por algún manifiesto no retirado de los que le enviaron todos los almacenes: sus segmentos, su segmento inicial y su original.
2. Borra **sus propias copias** de los objetos no marcados con más de `DTN_GC_GRACE_SECONDS` de antigüedad (ver «Cómo borra un almacén un objeto sin uso»). Cada almacén limpia solo lo suyo, así que la limpieza tampoco depende de ningún proceso único. En el prototipo la hace el agente de reparación, que pide el borrado a cada almacén.
3. Solo borra si respondieron todos los almacenes. Un manifiesto cuya única réplica está en un almacén que no responde no se conoce, y sus segmentos parecerían sin uso.
4. Escribir un objeto que ya existe renueva su antigüedad. Sin esto, una subida que reutiliza segmentos antiguos sin uso podría perderlos entre su escritura y la del manifiesto.
5. La antigüedad se cuenta desde la última escritura o desde que arrancó el almacén, lo que sea más reciente, con un reloj monótono. No depende de la hora del sistema, que puede saltar hacia delante al corregirse y hacer que un objeto recién escrito parezca viejo, y no hay que guardarla en disco: tras un reinicio, todo objeto vuelve a empezar con antigüedad 0, que es la dirección segura.
6. Los manifiestos y las lápidas de las pistas retiradas se conservan, para que la retirada siga siendo visible.

| Tipo | Declaración |
|---|---|
| Corrección | Un objeto referenciado por una pista vigente nunca se borra. |
| Supuesto | Toda subida termina antes de `DTN_GC_GRACE_SECONDS`. |
| Límite | Un almacén que se reinicia más a menudo que `DTN_GC_GRACE_SECONDS` no borra nada. |
| Límite | Mientras algún almacén no responde, no se borra nada. |

---

## Cómo borra un almacén un objeto sin uso

### El problema

La limpieza decide qué objetos no usa nadie y los borra (ver «Qué se hace con los objetos que nadie usa»). Entre la decisión y el borrado pasa tiempo, y en ese intervalo una subida puede volver a escribir el objeto, renovando su antigüedad, porque lo necesita. Si el borrado no lo tiene en cuenta, borra un objeto que una subida en curso acaba de confirmar.

### Posibles soluciones

**Borrado incondicional, `delete(id)`.** Simple, pero sufre exactamente la carrera descrita.

**Bloquear las subidas durante la limpieza.** Evita la carrera, pero detiene el servicio y exige coordinar a todos los clientes con quien limpia.

**Borrado condicional, `delete_if_older(id, seconds)`.** El almacén borra el objeto solo si, en el momento de borrar, su antigüedad supera `seconds`. La comprobación y el borrado se hacen bajo el cerrojo del índice, así que ninguna escritura del mismo objeto puede colarse entre ambos. La antigüedad la mide el propio almacén con su reloj monótono, así que no hay que comparar relojes de procesos distintos ni depender de la hora del sistema.

### Decisión

**Borrado condicional, `delete_if_older(id, seconds)`, con `seconds = DTN_GC_GRACE_SECONDS`.** Si el objeto fue reescrito después de que se decidiera borrarlo, el almacén no lo borra y responde que se conservó. En la versión nativa el almacén lo aplica a sus propias copias; en el prototipo lo pide el agente de reparación.

| Tipo | Declaración |
|---|---|
| Corrección | Un objeto escrito hace menos de `DTN_GC_GRACE_SECONDS` nunca se borra, aunque el almacén se reinicie entre medias o cambie la hora del sistema. |

---

## Qué pasa durante una partición

### El problema

Una partición separa los nodos en grupos que no se alcanzan entre sí, con clientes a cada lado. Ningún lado puede distinguir que el otro esté caído de que esté separado. Hay que decidir, para cada operación, si sigue funcionando en cada lado, qué puede ver de desactualizado un cliente y qué pasa al sanar la partición.

### Posibles soluciones

**Todo sigue funcionando en los dos lados.** Un lado con menos de N almacenes escribiría menos réplicas y las completaría al sanar (escritura descuidada con traspaso posterior). Máxima disponibilidad, pero rompe la garantía de que toda pista visible tiene todas sus réplicas: una pista confirmada con dos copias se pierde si cae uno de esos dos nodos antes de sanar.

**Leer en cualquier lado y escribir solo donde se alcanzan N almacenes.** Las lecturas no pueden ver datos desactualizados, porque los objetos no cambian: un cliente ve un objeto o no lo ve. Lo único que puede llegar tarde a un lado es una lápida. Las escrituras conservan sus garantías.

**Detener todas las operaciones en el lado pequeño.** Evitaría reproducir una pista retirada en ese lado, pero dejaría sin servicio a sus clientes aunque tengan las réplicas a su alcance.

### Decisión

**Leer en cualquier lado; subir y retirar solo con N almacenes alcanzables.**

Como cada escritura necesita N = 3 de S = 5 almacenes, y 3 es mayoría de 5, **en una partición solo un lado puede subir y retirar**. Los objetos no cambian, así que no hay escrituras contradictorias que reconciliar al sanar: solo copias y lápidas que faltan.

| Operación | Lado con 3 o más almacenes | Lado con 2 o menos |
|---|---|---|
| `upload` | Funciona | `Unavailable`, sin escribir nada (no puede comprobar las lápidas) |
| `search` / `list` | Funciona, `complete = true` | Lo que encuentra, con `complete = false` |
| `play` | Funciona | Las pistas con alguna réplica a su lado suenan, con `withdrawal_checked = false`; las demás, `Unavailable` |
| `withdraw` | Funciona | `Unavailable`, resultado incierto |

Es la misma tabla que con almacenes caídos, porque un almacén inaccesible cuenta como caído (ver «Modelo de fallos»).

**Al sanar:**

1. Los sondeos vuelven a responder, y los almacenes reanudan sus rondas de reparación.
2. La reparación copia a todos las lápidas escritas en el lado grande, y a los almacenes que correspondan las réplicas que falten.
3. Si la partición duró más de `DTN_STORE_LOST_SECONDS`, cada lado repuso en sus almacenes las réplicas que creía perdidas, y al sanar sobran copias. Se recortan cuando todos responden (ver «Cómo se recupera la redundancia perdida»).

El **tiempo de reconciliación** se cuenta desde que se restablece la red hasta que todas las lápidas están en todos los almacenes y cada objeto tiene sus N réplicas.

| Tipo | Declaración |
|---|---|
| Corrección | Durante una partición, ninguna subida ni retirada se confirma en un lado con menos de N almacenes alcanzables. |
| Corrección | Ningún lado entrega nunca datos distintos de los subidos. |
| Límite | En un lado con menos de N almacenes, se puede reproducir una pista cuya retirada se confirmó en el otro lado, y la sesión lo indica (`withdrawal_checked = false`). |
| Límite | Una retirada que respondió `Unavailable` en el lado pequeño puede acabar aplicada: dejó su lápida en los almacenes que alcanzaba, y al sanar la reparación la lleva a todos. Es el resultado incierto del contrato. Mientras tanto, unos clientes pueden verla y otros no; después, todos ven lo mismo. |
| Objetivo | Tras sanar, las lápidas llegan a todos los almacenes y cada objeto vuelve a N réplicas en el tiempo de reconciliación, que se mide. |

**En la versión nativa**, con nodos reales y una partición 2 | 3 de unos 20 s (`DTN_STORE_LOST_SECONDS` = 5, `DTN_REPAIR_INTERVAL_SECONDS` = 3, `DTN_GC_GRACE_SECONDS` = 20), el tiempo de reconciliación fue de entre 1,4 y 3,7 s en cuatro ejecuciones. En las dos en que se midió, las copias de más desaparecieron entre 11 y 12 s después de sanar.

---

## Quién puede hacer qué

### El problema

El sistema guarda audio con licencia y permite retirarlo, y sus nodos se piden copias y borrados entre sí. Sin identidad, cualquiera que alcance la red de los nodos puede leer, subir, retirar o hacerse pasar por un almacén y recibir réplicas. Hay que decidir quién es de confianza para qué, cómo se identifica cada uno y quién comprueba cada permiso.

### Posibles soluciones

**Sin autenticación.** Nada que construir, pero cualquiera puede retirar pistas o hacerse pasar por un almacén.

**Una clave compartida, con la que se firma cada mensaje** (HMAC). Impide que alguien de fuera escriba, pero quien tiene la clave lo puede todo: no hay papeles distintos, y robar la clave de un cliente equivale a robar la de un almacén. Las repeticiones exigen además números de secuencia o marcas de tiempo.

**TLS solo en los almacenes, con tokens para los clientes.** El cliente sabe con quién habla y presenta un token. Pero los almacenes no se identifican entre sí con la misma garantía, y el token viaja en cada petición.

**TLS mutuo con papeles en el certificado.** Cada nodo y cada cliente tiene un certificado firmado por una autoridad propia del sistema, y el canal autentica a los dos extremos. El papel va en el certificado, y cada almacén comprueba en cada petición si ese papel la permite. Exige emitir, distribuir y, si hace falta, renovar certificados.

### Decisión

**TLS mutuo en todas las conexiones, de cliente a almacén y entre almacenes, con el papel en el certificado.**

1. **Autoridad propia.** Una herramienta del sistema crea la autoridad de certificación y emite un certificado por nodo y por cliente, válidos un año. La clave privada de la autoridad no se copia a ningún nodo, y cada nodo recibe solo su propia clave. **Ningún proceso funciona sin certificado:** un modo sin protección seguiría funcionando si alguien olvidara configurarlo, y nadie lo notaría.
2. **Identidad.** Todo certificado lleva un papel y un nombre (`dtn://store/store-1`), y se comprueban al abrir cada conexión, antes de enviar nada. Quien se conecta a un almacén exige el nombre lógico que el archivo de miembros da para esa dirección y el papel `store`: un cliente cuyo certificado se llame `store-1` no puede hacerse pasar por él. Un almacén sin certificado válido no es un miembro y cuenta como uno que no responde; no detiene a los clientes, porque entonces bastaría con ocupar una dirección para pararlos a todos. Si ninguno es de confianza, lo que está mal es el certificado de quien pregunta, y la orden termina con un error de configuración.
3. **Papeles y permisos.** Cada almacén comprueba el papel antes de atender cada petición. Al escribir, además, según la clase del objeto, que solo se conoce por sus bytes: el almacén lo recibe en un archivo temporal, comprueba su hash y su clase, y solo entonces le da su nombre definitivo. Lo que no está en la tabla no lo puede pedir nadie:

| Papel | Puede |
|---|---|
| `listener` | Buscar, listar y leer objetos (reproducir) |
| `uploader` | Lo de `listener`, y escribir segmentos, originales y manifiestos |
| `curator` | Lo de `listener`, y escribir lápidas (retirar) |
| `store` | Lo que se piden los almacenes entre sí: `ping`, `survey` y los inventarios, leer y escribir objetos al reparar, incluidas las lápidas |
| `admin` | Lo de `listener`, y consultar las estadísticas de cada almacén |

Nadie pide a un almacén que borre: cada uno borra solo sus propias copias (ver «Qué se hace con los objetos que nadie usa»), así que esa petición no existe en la red.

Una conexión sin certificado válido se rechaza antes de llegar a ninguna operación. Una petición que el papel no permite se rechaza sin ningún efecto, con `Forbidden`: no es `Invalid`, porque la petición está bien formada, y quien la recibe no debe repetirla con la misma identidad. La orden `dtn` ya lo comprueba con el papel de su propio certificado antes de empezar, para no recodificar un archivo que ningún almacén aceptaría; ese `Forbidden` no lleva `op_id`, porque no empezó ninguna operación. Los almacenes lo comprueban igualmente, y su rechazo es el que cuenta.

4. **Repeticiones.** TLS impide reenviar tráfico capturado por alguien de fuera. Un cliente autorizado que repite una petición tampoco causa nada nuevo: escribir un objeto es idempotente, porque su identificador es su hash, y una retirada repetida no escribe una segunda lápida (ver «Cómo se retira una pista»).
5. **Provocar fallos** no es una operación del sistema: se hace desde la máquina que aloja los nodos, deteniendo contenedores o cambiando su red. Quien controla esa máquina lo controla todo.
6. **Secretos.** Ningún registro contiene claves privadas ni el contenido de los certificados; solo el nombre y el papel de quien pide. Cada petición atendida o rechazada, y cada conexión rechazada, queda en el registro del almacén.

Modelo de confianza:

| Componente | ¿De confianza? | Identidad | Autoridad | Supuesto |
|---|---|---|---|---|
| Almacén | Sí | Certificado con su nombre lógico | Sus copias y la reparación | Puede caer o no responder; no miente |
| Cliente `listener` | No | Certificado | Solo leer | Puede ser cualquiera con un certificado |
| Cliente `uploader` | Para subir | Certificado | Añadir objetos; nunca cambiar ni borrar uno, porque el identificador es su hash | Puede subir de más dentro de los límites de subida |
| Cliente `curator` | Para retirar | Certificado | Retirar pistas y grabaciones, de forma definitiva | Retira solo lo que no tiene licencia adecuada o está mal descrito |
| Operador de la máquina | Totalmente | Acceso a la máquina | Arrancar, detener y dañar nodos; emitir certificados | — |

| Tipo | Declaración |
|---|---|
| Corrección | Una petición de un cliente sin el papel necesario nunca tiene efecto en ningún almacén. |
| Corrección | Ningún proceso sin certificado de `store` recibe réplicas ni inventarios. |
| Límite | No hay revocación: un certificado robado vale hasta que se vuelve a crear la autoridad y todos los certificados. |
| Límite | No hay cuotas: un `uploader` puede llenar los discos dentro de los límites de cada subida. |
| Fuera de alcance | Un almacén que miente (oculta objetos o falsea inventarios) o una clave de la autoridad robada. |

**En el prototipo** no hay autenticación ni permisos: todo corre en una máquina y se confía en quien tiene acceso a ella.

---

## Cómo se observa el sistema

### El problema

Cada garantía de este documento tiene que poder comprobarse con evidencia (principio P7): seguir una operación a través de todos los nodos, saber cuántos intentos costó, ver la carga de cada almacén y reconstruir lo que vio cada cliente. Los relojes de los nodos no están sincronizados, así que ordenar por la hora de cada registro no basta para explicar qué causó qué.

### Posibles soluciones

**Registros de texto en cada nodo.** Sin nada que construir, pero no se pueden filtrar ni unir de forma fiable.

**Registros estructurados con identificadores estables.** Cada línea es JSON con el nodo, la encarnación y el identificador de la operación, así que se unen los de todos los nodos por operación sin depender de los relojes.

**Además, contadores y distribuciones por almacén.** Peticiones en curso, rechazos y latencias: dicen cómo está cada almacén sin recorrer registros.

**Además, un sistema de trazas distribuidas** con su propio colector. Da trazas con tiempos por tramo, pero añade un servicio más, y lo que aporta ya lo da el identificador de operación en los registros.

### Decisión

**Registros estructurados con identificadores estables, estadísticas por almacén e historia de operaciones en el cliente.**

1. **Registros.** Cada proceso escribe una línea JSON por evento, con `node`, `incarnation`, `op_id`, `attempt`, `event` y la hora del sistema, que solo sirve para situar aproximadamente. El cliente crea un `op_id` por operación lógica y lo envía en los metadatos de cada petición, así que el almacén registra el mismo. `attempt` distingue cada intento de la misma operación.
2. **Reunir.** Una orden (`cluster.sh trace OP_ID`) reúne los registros de todos los nodos y del cliente y muestra los de un `op_id`, ordenados por la hora de cada proceso. Entre nodos ese orden vale lo que valgan sus relojes; `attempt` dice con seguridad a qué petición corresponde cada línea.
3. **Estadísticas.** Cada almacén responde a `stats` con sus peticiones en curso (en total y de fondo), los rechazos por saturación, las peticiones por tipo, histogramas de latencia (para p50, p95 y p99), lo que copió y recortó la reparación, las copias que no pudo hacer en su última ronda y su encarnación. Como `ping`, se responde aunque el almacén esté saturado. Cada intervalo del histograma dobla al anterior, así que un percentil es una cota superior de como mucho el doble del valor real. Los identificadores de operación van a los registros, no a las estadísticas.
4. **Historia del cliente.** El cliente añade a `DTN_HISTORY_FILE` una línea por operación lógica, al invocarla y al terminar, con su `op_id`, sus argumentos y su resultado. Con las historias de varios clientes se comprueba, por ejemplo, que ninguna búsqueda completa devolvió una pista cuya retirada ya se había confirmado.
5. **Sin sistema de trazas aparte.**

**En el prototipo** hay registros con `op_id` en las órdenes, los almacenes y el agente, sin `incarnation` ni `attempt`, sin estadísticas y sin historia de operaciones.

---

## Parámetros

| Variable | Valor por defecto | Significado |
|---|---|---|
| `DTN_NUM_STORES` | 5 | Número de almacenes (S). |
| `DTN_REPLICAS` | 3 | Réplicas de cada objeto (N). |
| `DTN_SEGMENT_SECONDS` | 2 | Duración objetivo de cada segmento de audio. |
| `DTN_AUDIO_BITRATE` | 128k | Tasa objetivo de la recodificación. |
| `DTN_BUFFER_SECONDS` | 16 | Audio pedido o recibido por delante del punto de reproducción. |
| `DTN_PREROLL_SECONDS` | 4 | Audio recibido necesario para empezar a sonar. |
| `DTN_HEDGE_DELAY_MS` | sin fijar | Si se fija, sustituye al retraso adaptativo; `0` pide siempre a dos réplicas. |
| `DTN_HEDGE_MIN_MS` | 20 | Mínimo del retraso de duplicación adaptativo. Solo en la versión nativa. |
| `DTN_RETRY_BUDGET` | 0,2 | Fracción máxima de reintentos y duplicaciones sobre las peticiones de un cliente en los últimos 10 s. Solo en la versión nativa. |
| `DTN_TIMEOUT_MIN_MS` | 200 | Mínimo del plazo de sospecha. |
| `DTN_TIMEOUT_MAX_MS` | 2000 | Máximo del plazo de sospecha. |
| `DTN_MIN_WRITE_MBPS` | 2,5 | Caudal mínimo que se espera al escribir en un almacén sano, con la red de por medio, en MB/s; da el plazo de cada escritura según el tamaño del objeto. En el prototipo, 10. |
| `DTN_GIVE_UP_SECONDS` | 30 | Tiempo máximo sin conseguir un fragmento antes de terminar con `Unavailable`. |
| `DTN_READ_ATTEMPT_SECONDS` | 5 | Duración máxima de un intento de leer un fragmento; después se abandona y se reintenta. |
| `DTN_RETRY_FIRST_MS` | 100 | Primera espera entre reintentos de un fragmento que ninguna réplica sirvió; se duplica en cada reintento. |
| `DTN_RETRY_MAX_MS` | 2000 | Espera máxima entre reintentos de un fragmento. |
| `DTN_RESUME_SECONDS` | 0,5 | Audio decodificado necesario para salir de un corte. |
| `DTN_DATA_DIR` | `./data` | Directorio de datos. En el prototipo, cada almacén tiene en él su subdirectorio; en la versión nativa, es la carpeta del almacén en su nodo. |
| `DTN_FFMPEG` / `DTN_FFPROBE` | `ffmpeg` / `ffprobe` | Programas usados para recodificar, analizar y decodificar el audio. |
| `DTN_RAY_NAMESPACE` | `dtn` | Espacio de nombres de Ray donde viven los almacenes y el agente; todos los procesos de un mismo sistema usan el mismo. Solo en el prototipo. |
| `DTN_MEMBERS_FILE` | `members.json` | Archivo de miembros: nombre lógico y dirección de cada almacén. Solo en la versión nativa. |
| `DTN_STORE_NAME` | — | Nombre lógico del almacén que ejecuta este proceso. Solo en la versión nativa. |
| `DTN_TLS_CA` / `DTN_TLS_CERT` / `DTN_TLS_KEY` | — | Certificado de la autoridad, y certificado y clave propios del proceso. Solo en la versión nativa. |
| `DTN_STORE_CONCURRENCY` | 8 | Peticiones simultáneas por almacén. |
| `DTN_BACKGROUND_CONCURRENCY` | 2 | Peticiones simultáneas de trabajo de fondo por almacén (reparación, limpieza, integridad). Solo en la versión nativa. |
| `DTN_UPLOAD_PARALLELISM` | 8 | Escrituras simultáneas durante una subida. |
| `DTN_REPAIR_INTERVAL_SECONDS` | 30 | Periodo de la reparación. |
| `DTN_PROBE_INTERVAL_SECONDS` | 5 | Periodo de los sondeos entre almacenes. Solo en la versión nativa. |
| `DTN_STORE_LOST_SECONDS` | 60 | Tiempo sin responder tras el cual un almacén se da por perdido y se reponen sus objetos. |
| `DTN_RESTART_FIRST_MS` / `DTN_RESTART_MAX_MS` | 100 / 10000 | Espera mínima y máxima del supervisor antes de relanzar el almacén. Solo en la versión nativa. |
| `DTN_SCRUB_INTERVAL_SECONDS` | 3600 | Periodo de la comprobación de integridad en segundo plano. |
| `DTN_GC_GRACE_SECONDS` | 86400 | Antigüedad mínima de un objeto sin uso para borrarlo. |
| `DTN_UPLOAD_TIMEOUT_SECONDS` | 600 | Plazo total de una subida. |
| `DTN_SEARCH_TIMEOUT_MS` | 2000 | Plazo total de una búsqueda y de la consulta de lápidas; los almacenes que no responden antes quedan como no respondidos. |
| `DTN_WITHDRAW_TIMEOUT_SECONDS` | 30 | Plazo total de una retirada. |
| `DTN_MAX_UPLOAD_SECONDS` | 1200 | Duración máxima del audio de una subida. |
| `DTN_MAX_UPLOAD_BYTES` | 209715200 | Tamaño máximo del archivo subido (200 MB). |
| `DTN_LOG_FILE` | `logs/dtn.log` | Archivo donde las órdenes `dtn` y el panel añaden su registro (ver «Cómo se usa el sistema desde fuera»). |
| `DTN_HISTORY_FILE` | `logs/history.jsonl` | Archivo donde el cliente añade la historia de sus operaciones (ver «Cómo se observa el sistema»). Solo en la versión nativa. |
| `DTN_PANEL_PORT` | 8410 | Puerto del panel web. La dirección no se configura: siempre `127.0.0.1` (ver «Cómo se usa el sistema desde un navegador»). |

Todos se leen en un solo sitio y con la misma regla: una variable sin definir o vacía conserva su valor por defecto, y cualquier otro valor debe tener el formato correcto y pasar la validación antes de que el proceso haga nada. Cada componente recibe solo los parámetros que usa.

### Valores fijados con medidas

Cuatro de ellos se midieron en los cinco nodos, sin retraso de red y con 20 y 80 ms añadidos (experimento E5). Los demás son un punto de partida.

| Variable | Medida que lo justifica | Si es más corto o más bajo | Si es más largo o más alto |
|---|---|---|---|
| `DTN_STORE_LOST_SECONDS` = 60 | Un almacén apagado 40 s no provoca ninguna copia, y uno perdido se repone en 71 s | Con 15 o 30, ese mismo apagado de 40 s copia en vano todo lo que guarda | Con 120, los objetos pasan 128 s con una réplica menos en vez de 71 |
| `DTN_MIN_WRITE_MBPS` = 2,5 | Con 80 ms, la reparación recupera las 3 copias de originales de 26 MB en 3 de 3 ejecuciones | El plazo se alarga: si un almacén se cuelga a mitad de una escritura grande, se tarda más en sustituirlo. La espera no pasa de unos 13 s, lo que tarda la conexión en comprobar que el otro lado no responde | Con 10, esas copias se cortan y se vuelven a empezar, y no terminó ninguna de las 3 ejecuciones; con 5 terminó 1 de 3, con más datos que copiar en las que fallaron |
| `DTN_HEDGE_MIN_MS` = 20 | Un cliente que empieza a leer duplica 0,5 de cada 100 lecturas | Con 0–10 duplica de 3 a 6 de cada 100, sin bajar la latencia | Con 50 o 100, un almacén que se vuelve lento sube el percentil 99 de 27 ms a 54 o 104 |
| `DTN_RETRY_BUDGET` = 0,2 | Con un almacén lento, el percentil 99 es de 20 ms | Con 0 o 0,1 sube a unos 46 ms | Con 0,5 baja de 78 a 49 ms si hay 20 ms de retraso, y sin él no cambia; con 1, en sobrecarga aumentan los intentos |

`DTN_HEDGE_MIN_MS` solo influye sin retraso de red: con 20 ms o más, el retraso adaptativo ya lo supera.

| Tipo | Declaración |
|---|---|
| Límite | Con muchas escrituras pequeñas a la vez y retraso de red, algunas superan su plazo aunque el almacén esté sano. Depende de `DTN_TIMEOUT_MIN_MS`, no de `DTN_MIN_WRITE_MBPS`. No se pierde nada: la réplica se escribe también en el siguiente almacén del orden. |

---

## Cuestiones abiertas

- **Usar el sistema desde un navegador remoto.** Exigiría pasarelas sin estado, al menos tres, y reproducir en el navegador (ver «Qué interfaz se ofrece»). No forma parte del diseño actual.
